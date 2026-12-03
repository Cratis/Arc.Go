// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"fmt"
	"strings"

	"github.com/cratis/arc.go/internal/localization"
)

// MessageCatalog maps UI tags to message IDs and their text or templates.
// Arc does not interpret template syntax or supply language packs.
type MessageCatalog map[string]map[string]string

// WithCatalog registers an app or pack catalog before Build. Registration
// copies all entries and rejects overlapping language/ID pairs atomically.
func WithCatalog(b *Builder, catalog MessageCatalog) error {
	if b.attempted {
		return ErrFrozen
	}
	additions := make(MessageCatalog, len(catalog))
	for tag, entries := range catalog {
		canonical, ok := localization.CanonicalBase(tag)
		key := strings.ToLower(canonical)
		if !ok {
			return fmt.Errorf("%w: invalid catalog language %q", ErrInvalidOptions, tag)
		}
		if additions[key] == nil {
			additions[key] = make(map[string]string, len(entries))
		}
		for id, text := range entries {
			_, duplicate := additions[key][id]
			_, registered := b.messageCatalog[key][id]
			if id == "" || duplicate || registered {
				return fmt.Errorf("%w: empty or duplicate catalog message ID %q for %q", ErrInvalidOptions, id, tag)
			}
			additions[key][id] = text
		}
	}
	if b.messageCatalog == nil {
		b.messageCatalog = make(MessageCatalog)
	}
	for tag, entries := range additions {
		if b.messageCatalog[tag] == nil {
			b.messageCatalog[tag] = entries
			continue
		}
		for id, text := range entries {
			b.messageCatalog[tag][id] = text
		}
	}
	return nil
}

// Message looks up a registered ID in ctx's UI language, then in the configured
// default if present. It returns false when neither catalog contains the ID.
// Concurrent lookups are safe; Arc never mutates the catalog after Build.
func (a *Application) Message(ctx context.Context, id string) (string, bool) {
	if text, ok := a.messageCatalog[strings.ToLower(UILanguage(ctx))][id]; ok {
		return text, true
	}
	if a.localization != nil {
		text, ok := a.messageCatalog[strings.ToLower(a.localization.policy.Default)][id]
		return text, ok
	}
	return "", false
}
