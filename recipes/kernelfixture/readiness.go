// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package kernelfixture

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/testcontainers/testcontainers-go"
)

const (
	probeInterval = 500 * time.Millisecond
	probeTimeout  = 5 * time.Second
)

func waitUntilHealthy(ctx context.Context, container *testcontainers.DockerContainer, address string) (*tls.Config, error) {
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()
	last := errors.New("no probe completed")
	for {
		policy, err := probe(ctx, address)
		if err == nil {
			return policy, nil
		}
		if ctx.Err() == nil {
			last = err
		}
		if state, err := container.State(ctx); err == nil && !state.Running {
			return nil, fmt.Errorf("container exited with code %d before /health succeeded", state.ExitCode)
		}
		select {
		case <-ctx.Done():
			// The probe has its own deadline, so do not wrap its error as the cause.
			return nil, fmt.Errorf("waiting for /health: %w (last probe: %v)", ctx.Err(), last)
		case <-ticker.C:
		}
	}
}

// probe checks /health once and returns the policy that authenticated the reply.
func probe(ctx context.Context, address string) (*tls.Config, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	certificate, err := presentedCertificate(ctx, address)
	if err != nil {
		return nil, err
	}
	policy := trustOnly(certificate)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/health", nil)
	if err != nil {
		return nil, err
	}
	// A dedicated transport uses neither proxies nor redirects.
	transport := &http.Transport{TLSClientConfig: policy.Clone(), DisableKeepAlives: true}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if err := response.Body.Close(); err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("/health returned status %d", response.StatusCode)
	}
	return policy, nil
}

// presentedCertificate reads the certificate of the container this fixture has just
// started. The kernel generates it at startup, so there is nothing to verify it
// against yet. The connection carries no request and is closed after the handshake.
func presentedCertificate(ctx context.Context, address string) (*x509.Certificate, error) {
	dialer := &tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}}
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	certificate := connection.(*tls.Conn).ConnectionState().PeerCertificates[0]
	return certificate, connection.Close()
}

// trustOnly verifies normally against a pool holding just this certificate. The
// development certificate names localhost, whatever host Docker is reached through.
func trustOnly(certificate *x509.Certificate) *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "localhost"}
}
