// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

// WithFrameworkMessage adds a stable localization descriptor to a framework
// finding without changing its text or other data. It snapshots the arguments
// and retains the previous descriptor for hosts that don't enable localization.
// Application-authored findings should set ReasonDetail and MessageArguments
// directly instead.
func (r Result) WithFrameworkMessage(reason Reason, detail string, arguments map[string]any) Result {
	if r.previousDescriptor == nil {
		r.previousDescriptor = &messageDescriptor{r.Reason, r.ReasonDetail, scalarArguments(r.MessageArguments)}
	}
	r.Reason, r.ReasonDetail, r.MessageArguments = reason, &detail, scalarArguments(arguments)
	return r
}

// WithoutFrameworkMessage restores the descriptor from before the first call to
// WithFrameworkMessage. It leaves other findings, including authored ones, alone.
func (r Result) WithoutFrameworkMessage() Result {
	if old := r.previousDescriptor; old != nil {
		r.Reason, r.ReasonDetail, r.MessageArguments = old.reason, old.detail, scalarArguments(old.arguments)
		r.previousDescriptor = nil
	}
	return r
}

type messageDescriptor struct {
	reason    Reason
	detail    *string
	arguments map[string]any
}
