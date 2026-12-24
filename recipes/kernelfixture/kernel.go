// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package kernelfixture starts a disposable Chronicle development kernel in Docker
// for integration tests. It never skips: a missing Docker daemon is an error.
//
// The package is recipe source, not a supported import dependency. It imports only
// Testcontainers and the standard library, so any Chronicle consumer can reuse it.
package kernelfixture

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/log"
)

const (
	// DefaultImage is the kernel this repository's integration workflow verifies.
	DefaultImage = "cratis/chronicle:19.274.2-development"
	// DefaultStartupTimeout bounds a whole Start, including an image pull.
	DefaultStartupTimeout = 4 * time.Minute

	kernelPort     = "35000/tcp"
	cleanupTimeout = 30 * time.Second

	// Public credentials built into development kernels. They protect nothing.
	developmentClientID     = "chronicle-dev-client"
	developmentClientSecret = "chronicle-dev-secret"
)

// ErrClosed reports that a kernel no longer accepts dependents.
var ErrClosed = errors.New("kernelfixture: kernel is closed")

type config struct {
	image          string
	startupTimeout time.Duration
	customizers    []testcontainers.ContainerCustomizer
}

// Option configures Start.
type Option func(*config)

// WithImage selects a development kernel image other than DefaultImage.
func WithImage(image string) Option { return func(c *config) { c.image = image } }

// WithStartupTimeout replaces DefaultStartupTimeout. It must be positive.
func WithStartupTimeout(timeout time.Duration) Option {
	return func(c *config) { c.startupTimeout = timeout }
}

// Kernel is a running development kernel owned by the caller, who must Close it.
type Kernel struct {
	address   string
	tls       *tls.Config
	terminate func(context.Context) error

	mu         sync.Mutex
	dependents []func(context.Context) error
	done       chan struct{} // Non-nil once shutdown has begun.
	err        error         // Written before done is closed.
}

// Start runs a kernel and returns once its /health endpoint succeeds. Health does
// not mean that a client has registered or that an observer has caught up.
//
// A failed or canceled Start terminates the container within its own cleanup
// budget and returns the startup error joined with any cleanup error.
func Start(ctx context.Context, options ...Option) (*Kernel, error) {
	settings := config{image: DefaultImage, startupTimeout: DefaultStartupTimeout}
	for _, option := range options {
		option(&settings)
	}
	if strings.TrimSpace(settings.image) == "" {
		return nil, errors.New("kernelfixture: image must not be empty")
	}
	if settings.startupTimeout <= 0 {
		return nil, errors.New("kernelfixture: startup timeout must be positive")
	}
	startup, cancel := context.WithTimeout(ctx, settings.startupTimeout)
	defer cancel()

	container, err := create(startup, settings)
	terminate := func(ctx context.Context) error {
		if container == nil {
			return nil
		}
		if err := container.Terminate(ctx); err != nil {
			return fmt.Errorf("kernelfixture: terminate container: %w", err)
		}
		return nil
	}
	var address string
	var policy *tls.Config
	if err == nil {
		address, policy, err = run(startup, container)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("kernelfixture: start kernel: %w", err), withCleanupBudget(ctx, terminate))
	}
	return &Kernel{address: address, tls: policy, terminate: terminate}, nil
}

// Address is the host and mapped port that Docker reports for this kernel.
func (k *Kernel) Address() string { return k.address }

// Endpoint is the chronicle:// connection string, without credentials.
func (k *Kernel) Endpoint() string { return "chronicle://" + k.address }

// Credentials returns the public development client ID and secret.
func (k *Kernel) Credentials() (clientID, clientSecret string) {
	return developmentClientID, developmentClientSecret
}

// TLSConfig returns a new development-only policy that trusts exactly the
// certificate this kernel presented during Start, and no other.
func (k *Kernel) TLSConfig() *tls.Config { return k.tls.Clone() }

// OnClose registers a dependent, such as a client's CloseContext method, to close
// before the container. Dependents close in reverse registration order and must
// return when their context ends. After Close has begun it returns ErrClosed and
// the caller keeps ownership.
func (k *Kernel) OnClose(dependent func(context.Context) error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.done != nil {
		return ErrClosed
	}
	k.dependents = append(k.dependents, dependent)
	return nil
}

// Close closes every dependent, then terminates the container, and joins all
// errors. Repeated and concurrent calls share one shutdown and its result.
//
// The context bounds only the wait: if it ends first, Close returns its error and
// the shutdown continues in the background with its own budget.
func (k *Kernel) Close(ctx context.Context) error {
	k.mu.Lock()
	if k.done == nil {
		k.done = make(chan struct{})
		go k.shutdown(ctx, k.dependents)
		k.dependents = nil
	}
	done := k.done
	k.mu.Unlock()

	select {
	case <-done:
		return k.err
	default:
	}
	select {
	case <-done:
		return k.err
	case <-ctx.Done():
		return fmt.Errorf("kernelfixture: shutdown is still running: %w", ctx.Err())
	}
}

func (k *Kernel) shutdown(ctx context.Context, dependents []func(context.Context) error) {
	defer close(k.done)
	k.err = errors.Join(
		withCleanupBudget(ctx, func(ctx context.Context) error {
			var errs []error
			for i := len(dependents) - 1; i >= 0; i-- {
				errs = append(errs, dependents[i](ctx))
			}
			return errors.Join(errs...)
		}),
		withCleanupBudget(ctx, k.terminate),
	)
}

// withCleanupBudget ignores the caller's cancellation, which is often the reason
// for cleaning up, but keeps its context values.
func withCleanupBudget(ctx context.Context, cleanup func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	return cleanup(ctx)
}

// create returns a non-nil container whenever Docker reported one, even on error.
func create(ctx context.Context, settings config) (*testcontainers.DockerContainer, error) {
	ctx, guard, cancel := creationContext(ctx)
	defer cancel()
	customizers := append([]testcontainers.ContainerCustomizer{
		testcontainers.WithNoStart(),
		testcontainers.WithExposedPorts(kernelPort),
		// Testcontainers otherwise writes the kernel's output to stderr on failure.
		testcontainers.WithLogger(log.NewNoopLogger()),
		testcontainers.WithAdditionalLifecycleHooks(testcontainers.ContainerLifecycleHooks{
			PreCreates: []testcontainers.ContainerRequestHook{guard},
		}),
	}, settings.customizers...)
	return testcontainers.Run(ctx, settings.image, customizers...)
}

// creationContext follows parent until guard runs, just before Docker is asked to
// create the container. From then on parent's cancellation arrives cleanupTimeout
// late: an interrupted create request can leave a container without returning its
// ID, and nothing could then terminate it.
func creationContext(parent context.Context) (context.Context, testcontainers.ContainerRequestHook, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	creating := make(chan struct{})
	stop := context.AfterFunc(parent, func() {
		select {
		case <-creating:
			select {
			case <-time.After(cleanupTimeout):
			case <-ctx.Done():
			}
		default:
		}
		cancel()
	})
	guard := func(context.Context, testcontainers.ContainerRequest) error {
		close(creating)
		// Parent may have ended before creating closed; ctx is then being canceled.
		return parent.Err()
	}
	return ctx, guard, func() { stop(); cancel() }
}

func run(ctx context.Context, container *testcontainers.DockerContainer) (string, *tls.Config, error) {
	if err := container.Start(ctx); err != nil {
		return "", nil, err
	}
	address, err := container.PortEndpoint(ctx, kernelPort, "")
	if err != nil {
		return "", nil, fmt.Errorf("mapped port: %w", err)
	}
	policy, err := waitUntilHealthy(ctx, container, address)
	return address, policy, err
}
