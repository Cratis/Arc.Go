// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
)

// ErrClosed means rehearsal instances were stopped and create nothing more.
var ErrClosed = errors.New("rehearsal instances are closed")

// sectionPrefix is the section holding every rehearsal's overlay: rehearsals:<Name>:<key>.
const sectionPrefix = "rehearsals"

// Configuration holds flat configuration values, with ":" separating sections as in
// "PartnerApi:BaseUrl". A rehearsal sets its own value for a key at rehearsals:<Name>:<key>, and
// falls back to the production value for every key it does not set. Keys are matched without
// regard to case, and "__" is read as ":" so environment variables can name any key. A nil
// *Configuration holds nothing. It is immutable and safe for concurrent use.
type Configuration struct {
	values map[string]string
}

// NewConfiguration copies the values into a [Configuration].
func NewConfiguration(values map[string]string) *Configuration {
	configuration := &Configuration{values: make(map[string]string, len(values))}
	for key, value := range values {
		configuration.values[normalizeKey(key)] = value
	}
	return configuration
}

// ConfigurationFromEnvironment reads KEY=VALUE entries, such as os.Environ(), whose key starts
// with prefix; the prefix is removed. "__" separates sections, as in
// rehearsals__Staging__PartnerApi__BaseUrl.
func ConfigurationFromEnvironment(environment []string, prefix string) *Configuration {
	values := map[string]string{}
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || len(key) < len(prefix) {
			continue
		}
		if !strings.EqualFold(key[:len(prefix)], prefix) || key == prefix {
			continue
		}
		values[key[len(prefix):]] = value
	}
	return NewConfiguration(values)
}

func normalizeKey(key string) string {
	return strings.ToLower(strings.Trim(strings.ReplaceAll(key, "__", ":"), ":"))
}

func overlayKey(rehearsal Name, key string) string {
	return sectionPrefix + ":" + strings.ToLower(string(rehearsal)) + ":" + normalizeKey(key)
}

// For returns the configuration as the rehearsal sees it; the empty name is production.
func (c *Configuration) For(rehearsal Name) View { return View{configuration: c, rehearsal: rehearsal} }

// Current returns the configuration as the rehearsal of ctx sees it.
func (c *Configuration) Current(ctx context.Context) View { return c.For(FromContext(ctx).Name()) }

// HasOwnSection reports whether the rehearsal sets any value of its own in the section.
func (c *Configuration) HasOwnSection(rehearsal Name, section string) bool {
	if c == nil || rehearsal == "" {
		return false
	}
	prefix := overlayKey(rehearsal, section) + ":"
	for key := range c.values {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// Gap is a section a rehearsal has no value of its own in, so it uses production's.
type Gap struct {
	Rehearsal Name
	Section   string
}

// Gaps returns, for each declared rehearsal and section, where the rehearsal uses production's
// configuration. It is information: falling back is how rehearsals work.
func (c *Configuration) Gaps(rehearsals *Set, sections ...string) []Gap {
	var gaps []Gap
	for _, definition := range rehearsals.All() {
		for _, section := range sections {
			if !c.HasOwnSection(definition.Name, section) {
				gaps = append(gaps, Gap{Rehearsal: definition.Name, Section: section})
			}
		}
	}
	return gaps
}

// View is the configuration as one rehearsal, or production, sees it.
type View struct {
	configuration *Configuration
	rehearsal     Name
}

// Rehearsal returns the rehearsal of the view, empty for production.
func (v View) Rehearsal() Name { return v.rehearsal }

// Value returns the rehearsal's value for the key, or production's when the rehearsal does not
// set it.
func (v View) Value(key string) (string, bool) {
	if v.configuration == nil {
		return "", false
	}
	if v.rehearsal != "" {
		if value, ok := v.configuration.values[overlayKey(v.rehearsal, key)]; ok {
			return value, true
		}
	}
	value, ok := v.configuration.values[normalizeKey(key)]
	return value, ok
}

// Section returns the values below the section, with the rehearsal's values over production's
// key by key. Keys are relative to the section and lowercase.
func (v View) Section(section string) Section {
	values := map[string]string{}
	if v.configuration == nil {
		return Section{values: values}
	}
	production := normalizeKey(section)
	if production != "" {
		production += ":"
	}
	v.configuration.collectSection(values, production)
	if production == "" {
		removeRehearsalSections(values)
	}
	if v.rehearsal != "" {
		overlay := sectionPrefix + ":" + strings.ToLower(string(v.rehearsal)) + ":"
		if production != "" {
			overlay += production
		}
		v.configuration.collectSection(values, overlay)
	}
	return Section{values: values}
}

func (c *Configuration) collectSection(values map[string]string, prefix string) {
	for key, value := range c.values {
		if relative, ok := strings.CutPrefix(key, prefix); ok && relative != "" {
			values[relative] = value
		}
	}
}

func removeRehearsalSections(values map[string]string) {
	for key := range values {
		if key == sectionPrefix || strings.HasPrefix(key, sectionPrefix+":") {
			delete(values, key)
		}
	}
}

// Section is a section of configuration as one rehearsal sees it.
type Section struct {
	values map[string]string
}

// Value returns the value of the key, relative to the section and matched without regard to case.
func (s Section) Value(key string) (string, bool) {
	value, ok := s.values[normalizeKey(key)]
	return value, ok
}

// Keys returns the keys of the section, relative to it, lowercase and sorted.
func (s Section) Keys() []string {
	keys := make([]string, 0, len(s.values))
	for key := range s.values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// Factory creates the instance of a rehearsal from its configuration section; the empty name
// is production.
type Factory[T any] func(ctx context.Context, rehearsal Name, section Section) (T, error)

// Instances keeps one instance per rehearsal, such as a client of a third party's test system,
// created on first use from the rehearsal's section of configuration. It is safe for
// concurrent use. Register it with the application lifecycle so Stop closes the instances.
type Instances[T any] struct {
	configuration *Configuration
	section       string
	factory       Factory[T]
	mu            sync.Mutex
	slots         map[string]*slot[T]
	created       []T
	closed        bool
}

type slot[T any] struct {
	mu    sync.Mutex
	done  bool
	value T
}

// NewInstances keeps instances of the section, created by factory.
func NewInstances[T any](configuration *Configuration, section string, factory Factory[T]) *Instances[T] {
	return &Instances[T]{configuration: configuration, section: section, factory: factory, slots: map[string]*slot[T]{}}
}

// Section returns the configuration section the instances are created from.
func (i *Instances[T]) Section() string { return i.section }

// For returns the rehearsal's instance, creating it on first use; the empty name is production.
// A failed creation is returned and tried again on the next use.
// After Stop it returns ErrClosed and creates nothing, including for lookups already waiting.
func (i *Instances[T]) For(ctx context.Context, rehearsal Name) (T, error) {
	var zero T
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return zero, ErrClosed
	}
	key := strings.ToLower(string(rehearsal))
	s := i.slots[key]
	if s == nil {
		s = &slot[T]{}
		i.slots[key] = s
	}
	i.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if i.isClosed() {
		return zero, ErrClosed
	}
	if s.done {
		return s.value, nil
	}
	value, err := i.factory(ctx, rehearsal, i.configuration.For(rehearsal).Section(i.section))
	if err != nil {
		return zero, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		_ = closeInstance(value)
		return zero, ErrClosed
	}
	s.done, s.value = true, value
	i.created = append(i.created, value)
	return value, nil
}

func (i *Instances[T]) isClosed() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.closed
}

// Current returns the instance of the rehearsal ctx runs in.
func (i *Instances[T]) Current(ctx context.Context) (T, error) {
	return i.For(ctx, FromContext(ctx).Name())
}

// Start does nothing; instances are created on first use.
func (i *Instances[T]) Start(context.Context) error { return nil }

// Stop closes every created instance that is an [io.Closer], newest first, and creates nothing
// more.
func (i *Instances[T]) Stop(context.Context) error {
	i.mu.Lock()
	created := i.created
	i.created, i.closed = nil, true
	i.mu.Unlock()
	var err error
	for index := len(created) - 1; index >= 0; index-- {
		err = errors.Join(err, closeInstance(created[index]))
	}
	return err
}

func closeInstance(value any) error {
	if closer, ok := value.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}
