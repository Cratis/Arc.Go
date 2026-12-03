// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package localization

import "context"

type descriptorsKey struct{}

// WithDescriptors carries the admitting application's localization policy into
// framework validation. Setting a UI language alone does not enable descriptors.
func WithDescriptors(ctx context.Context, enabled bool) context.Context {
	if DescriptorsEnabled(ctx) == enabled {
		return ctx
	}
	return context.WithValue(ctx, descriptorsKey{}, enabled)
}

// DescriptorsEnabled reports whether to enrich framework findings for this work.
func DescriptorsEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, _ := ctx.Value(descriptorsKey{}).(bool)
	return enabled
}
