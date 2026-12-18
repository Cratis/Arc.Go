// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"log/slog"

	"github.com/cratis/arc.go/rehearsals"
)

func (a *Application) warnStartupSettings(ctx context.Context, startErr error) {
	logger := a.options.Logger
	if startErr != nil || logger == nil {
		return
	}
	if a.discovery == discoveryAnonymous && a.options.Environment != "Development" {
		logger.WarnContext(ctx, "Anonymous Arc discovery enabled outside Development")
	}
	warnLegacyOverrideSettings(ctx, logger, a.options.Switching)
}

//nolint:staticcheck // Startup must report use of the deprecated settings.
func warnLegacyOverrideSettings(ctx context.Context, logger *slog.Logger, switching rehearsals.SwitchingOptions) {
	permissionConfigured := switching.OverridePermission != rehearsals.PermissionNone
	rolesConfigured := len(switching.OverrideRoles) != 0
	if permissionConfigured || rolesConfigured {
		logger.WarnContext(ctx, "Deprecated rehearsal override settings are ignored; declare overrides on the rehearsal instead",
			"overridePermissionConfigured", permissionConfigured, "overrideRolesConfigured", rolesConfigured)
	}
}
