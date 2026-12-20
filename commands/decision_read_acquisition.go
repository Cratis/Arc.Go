// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"context"
	"reflect"

	boundary "github.com/cratis/arc.go/internal/pipeline"
)

type decisionMode uint8

const (
	decisionProtected decisionMode = iota + 1
	decisionValidation
)

type decisionTarget struct {
	provider              *DecisionProvider
	model                 reflect.Type
	store, namespace, key string
}

type decisionPending struct {
	done  chan struct{}
	read  *DecisionRead
	issue *issuedRead
	err   error
}

type decisionReads struct {
	mode   decisionMode
	reads  map[decisionTarget]*decisionPending
	issued map[*DecisionRead]*issuedRead
}

var decisionState = NewStateKey[*decisionReads]()

func prepareDecisionRead(ctx context.Context, inv *Invocation, key decisionTarget) (pending *decisionPending, state *decisionReads, first bool, err error) {
	err = withState(ctx, inv, func(e *Execution) error {
		var err error
		state, err = decisionsFor(e, key.provider)
		if err != nil {
			return err
		}
		pending = state.reads[key]
		if pending == nil {
			pending = &decisionPending{done: make(chan struct{})}
			state.reads[key], first = pending, true
		}
		return nil
	})
	return pending, state, first, err
}

// decisionsFor admits the frame and the target's provider, then returns the
// frame-local cache, creating it on first admitted use. The state lives in the
// frame, so nested commands and validation-only runs never share provenance, and
// it is discarded when the frame ends. Called under the state locks only.
func decisionsFor(e *Execution, provider *DecisionProvider) (*decisionReads, error) {
	f := e.frame
	if f.registration.decisions != DecisionsProtected {
		return nil, ErrDecisionProfile
	}
	if err := checkDecisionRegistration(f.registration); err != nil {
		return nil, err
	}
	if f.pipeline == nil {
		return nil, ErrDecisionProfile
	}
	if _, certified := f.pipeline.decisionProviders[provider]; !certified {
		return nil, ErrDecisionProfile
	}
	if !f.snapshot.validationOnly && len(f.pipeline.terminal) == 0 {
		return nil, ErrDecisionProfile // no completion owner can enroll the read
	}
	return f.decisionReadCache(), nil
}

func (f *frame) decisionReadCache() *decisionReads {
	if state := f.cachedDecisionReads(); state != nil {
		return state
	}
	if f.state == nil {
		f.state = make(map[*stateIdentity]any)
	}
	mode := decisionProtected
	if f.snapshot.validationOnly {
		mode = decisionValidation
	}
	state := &decisionReads{mode: mode, reads: make(map[decisionTarget]*decisionPending), issued: make(map[*DecisionRead]*issuedRead)}
	f.state[decisionState.identity] = stateValue[*decisionReads]{state}
	return state
}

func (f *frame) cachedDecisionReads() *decisionReads {
	value, _ := f.state[decisionState.identity].(stateValue[*decisionReads])
	return value.value
}

func currentDecisionReads(e *Execution) (*decisionReads, error) {
	state := e.frame.cachedDecisionReads()
	if state == nil {
		return nil, ErrDecisionRead
	}
	return state, nil
}

func (s *decisionReads) isCurrent(e *Execution) bool {
	current, err := currentDecisionReads(e)
	return err == nil && current == s
}

func (p *decisionPending) acquire(ctx context.Context, inv *Invocation, state *decisionReads, source DecisionSource) {
	// Call converts a panic to an error too, so all waiters are released and
	// a failed/panicking acquisition never leaves a permanently pending entry.
	p.err = boundary.Call(ctx, func(ctx context.Context) error {
		value, err := acquireDecisionValue(ctx, inv, source)
		if err != nil {
			return err
		}
		if nilValue(value) {
			return ErrDecisionRead
		}
		if err := inv.Execution().Check(ctx); err != nil {
			return err
		}
		if err := source.Check(ctx, value); err != nil {
			return err
		}
		return withState(ctx, inv, func(e *Execution) error {
			if !state.isCurrent(e) {
				return ErrDecisionRead
			}
			p.issue = &issuedRead{value: value, check: source.Check}
			p.read = &DecisionRead{issue: p.issue}
			return nil
		})
	})
	close(p.done)
}

func acquireDecisionValue(ctx context.Context, inv *Invocation, source DecisionSource) (any, error) {
	if err := inv.Execution().Check(ctx); err != nil {
		return nil, err
	}
	if err := source.Admit(ctx); err != nil {
		return nil, err
	}
	if err := inv.Execution().Check(ctx); err != nil {
		return nil, err
	}
	return source.Acquire(ctx)
}
