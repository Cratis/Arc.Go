// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/cratis/arc.go/rehearsals"
)

// The v1 availability override encoding.
const (
	// OverrideEncodingVersion is the version prefix of the override text.
	OverrideEncodingVersion = "v1"
	// MaximumOverrideLength is the longest override text that is decoded.
	MaximumOverrideLength = 16384
	// AudienceEntryPrefix prefixes an audience entry of the override manifest.
	AudienceEntryPrefix = "audience:"
	// PartEntryPrefix prefixes a part path entry of the override manifest.
	PartEntryPrefix = "part:"
	// SwitchedOff is the cause of a part an override switched off.
	SwitchedOff = "Switched off by an availability override"
)

// Errors of decoding override text. A value that cannot be decoded is dropped and logged; it
// never fails the request.
var (
	// ErrOverridesMalformed means the text is not v1.<manifestVersion>.<base64url> in canonical form.
	ErrOverridesMalformed = errors.New("the availability overrides are malformed")
	// ErrOverridesUnsupportedEncoding means the text is not version v1.
	ErrOverridesUnsupportedEncoding = errors.New("the availability overrides use an unsupported encoding")
	// ErrOverridesManifestVersionMismatch means the text was encoded against other entries.
	ErrOverridesManifestVersionMismatch = errors.New("the availability overrides were encoded against another manifest version")
	// ErrOverridesUnassignedSwitchValue means an entry uses the reserved value 11.
	ErrOverridesUnassignedSwitchValue = errors.New("the availability overrides use the reserved switch value")
)

// Switch is what an override does to an entry.
type Switch uint8

const (
	// SwitchNone leaves the entry as the gates decide.
	SwitchNone Switch = 0
	// SwitchOn switches the entry on.
	SwitchOn Switch = 1
	// SwitchOff switches the entry off.
	SwitchOff Switch = 2
)

// OverrideManifest is the ordered list of entries override bits are indexed against, and its version.
type OverrideManifest struct {
	Entries []string
	Version string
}

// NewOverrideManifest orders the entries: the audiences sorted ordinal and prefixed "audience:",
// then the part paths sorted ordinal and prefixed "part:". The version is the first 16 lowercase
// hex characters of SHA-256 over the entries joined with "\n", in UTF-8.
func NewOverrideManifest(audiences, partPaths []string) OverrideManifest {
	ordered := func(values []string, prefix string) []string {
		values = slices.Clone(values)
		slices.Sort(values)
		values = slices.Compact(values)
		for i, value := range values {
			values[i] = prefix + value
		}
		return values
	}
	entries := append(ordered(audiences, AudienceEntryPrefix), ordered(partPaths, PartEntryPrefix)...)
	hash := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return OverrideManifest{Entries: entries, Version: hex.EncodeToString(hash[:])[:16]}
}

// Overrides are what a caller switches for its own requests.
type Overrides struct {
	EnabledAudiences  []string `json:"enabledAudiences"`
	DisabledAudiences []string `json:"disabledAudiences"`
	EnabledPaths      []string `json:"enabledPaths"`
	DisabledPaths     []string `json:"disabledPaths"`
}

// IsEmpty reports whether nothing is switched.
func (o Overrides) IsEmpty() bool {
	return len(o.EnabledAudiences) == 0 && len(o.DisabledAudiences) == 0 && len(o.EnabledPaths) == 0 && len(o.DisabledPaths) == 0
}

// PermittedBy keeps what the permission allows: everything for widen, only what is switched off
// for narrow, and nothing for none.
func (o Overrides) PermittedBy(permission rehearsals.Permission) Overrides {
	switch permission {
	case rehearsals.PermissionWiden:
		return o.normalized()
	case rehearsals.PermissionNarrow:
		return Overrides{DisabledAudiences: o.DisabledAudiences, DisabledPaths: o.DisabledPaths}.normalized()
	default:
		return Overrides{}.normalized()
	}
}

func (o Overrides) normalized() Overrides {
	clean := func(values []string) []string {
		cleaned := []string{}
		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" {
				cleaned = append(cleaned, value)
			}
		}
		slices.Sort(cleaned)
		return slices.Compact(cleaned)
	}
	return Overrides{clean(o.EnabledAudiences), clean(o.DisabledAudiences), clean(o.EnabledPaths), clean(o.DisabledPaths)}
}

// EncodeOverrides writes the switches, by entry, as v1.<manifestVersion>.<base64url>: two bits
// per entry in entry order, least significant bit first, without trailing zero bytes or padding.
func EncodeOverrides(manifest OverrideManifest, switches map[string]Switch) string {
	bytes := make([]byte, (len(manifest.Entries)*2+7)/8)
	for index, entry := range manifest.Entries {
		if value := switches[entry]; value == SwitchOn || value == SwitchOff {
			bytes[index/4] |= byte(value) << ((index % 4) * 2)
		}
	}
	length := len(bytes)
	for length > 0 && bytes[length-1] == 0 {
		length--
	}
	return OverrideEncodingVersion + "." + manifest.Version + "." + base64.RawURLEncoding.EncodeToString(bytes[:length])
}

// DecodeOverrides reads override text against the manifest. Decoding is strict: canonical
// base64url only, no bits beyond the entries, and at most [MaximumOverrideLength] characters.
// Errors are one of the ErrOverrides values.
func DecodeOverrides(text string, manifest OverrideManifest) (Overrides, error) {
	if len(text) > MaximumOverrideLength {
		return Overrides{}, ErrOverridesMalformed
	}
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return Overrides{}, ErrOverridesMalformed
	}
	if parts[0] != OverrideEncodingVersion {
		return Overrides{}, ErrOverridesUnsupportedEncoding
	}
	if len(parts[1]) != 16 || strings.IndexFunc(parts[1], func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') }) >= 0 {
		return Overrides{}, ErrOverridesMalformed
	}
	if parts[1] != manifest.Version {
		return Overrides{}, ErrOverridesManifestVersionMismatch
	}
	// The decoder skips line breaks; only the base64url alphabet itself is canonical.
	if strings.IndexFunc(parts[2], func(c rune) bool {
		return (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_'
	}) >= 0 {
		return Overrides{}, ErrOverridesMalformed
	}
	bytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || len(bytes) > (len(manifest.Entries)*2+7)/8 || bitsBeyond(bytes, len(manifest.Entries)) {
		return Overrides{}, ErrOverridesMalformed
	}
	var overrides Overrides
	for index := 0; index < len(manifest.Entries) && index/4 < len(bytes); index++ {
		value := Switch(bytes[index/4]>>((index%4)*2)) & 3
		if value == 3 {
			return Overrides{}, ErrOverridesUnassignedSwitchValue
		}
		if value == SwitchNone {
			continue
		}
		entry := manifest.Entries[index]
		if audience, ok := strings.CutPrefix(entry, AudienceEntryPrefix); ok {
			if value == SwitchOn {
				overrides.EnabledAudiences = append(overrides.EnabledAudiences, audience)
			} else {
				overrides.DisabledAudiences = append(overrides.DisabledAudiences, audience)
			}
		} else if path, ok := strings.CutPrefix(entry, PartEntryPrefix); ok {
			if value == SwitchOn {
				overrides.EnabledPaths = append(overrides.EnabledPaths, path)
			} else {
				overrides.DisabledPaths = append(overrides.DisabledPaths, path)
			}
		}
	}
	return overrides.normalized(), nil
}

func bitsBeyond(bytes []byte, entries int) bool {
	used := entries * 2
	if len(bytes)*8 <= used {
		return false
	}
	inLast := used - (len(bytes)-1)*8
	last := bytes[len(bytes)-1]
	if inLast <= 0 {
		return last != 0
	}
	return last>>inLast != 0
}

// Segments are the module, the feature (and its sub-features) and the slice of the part, the
// segments override part paths are made of.
func (p Part) Segments() []string {
	segments := []string{}
	for _, value := range []string{p.Module, p.Feature, p.Slice} {
		for _, segment := range strings.Split(value, ".") {
			if segment != "" {
				segments = append(segments, segment)
			}
		}
	}
	return segments
}

// overrideOf decides what the overrides do to a part: off wins over on, and a path covers
// everything beneath it.
func overrideOf(part Part, overrides Overrides) Switch {
	if len(overrides.EnabledPaths) == 0 && len(overrides.DisabledPaths) == 0 {
		return SwitchNone
	}
	segments := part.Segments()
	for _, path := range overrides.DisabledPaths {
		if within(segments, path) {
			return SwitchOff
		}
	}
	for _, path := range overrides.EnabledPaths {
		if within(segments, path) {
			return SwitchOn
		}
	}
	return SwitchNone
}

// partPaths are every module, feature and slice path of the parts, as override entries name them.
func partPaths(parts []Part) []string {
	var paths []string
	for _, part := range parts {
		segments := part.Segments()
		for length := 1; length <= len(segments); length++ {
			paths = append(paths, strings.Join(segments[:length], "/"))
		}
	}
	return paths
}

// within reports whether the path segments are, or sit beneath, the "/"-separated ancestor.
func within(segments []string, ancestor string) bool {
	parts := strings.FieldsFunc(ancestor, func(c rune) bool { return c == '/' })
	return len(parts) > 0 && len(parts) <= len(segments) && slices.Equal(parts, segments[:len(parts)])
}
