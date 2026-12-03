<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

# UI language localization

Set `arc.Options.Localization` when creating a builder to negotiate the UI language. If you leave it `nil`, Arc does not negotiate a language or add localization headers. The selection does not change number or date formatting, time zones, JSON, or stored data.

```go
b, err := arc.NewBuilder(arc.Options{
    Localization: &arc.LocalizationOptions{
        Languages: []string{"en", "fr", "nb-NO"},
        Default:   "en",
        Aliases:   map[string]string{"no": "nb"},
    },
})
```

The supported languages must be distinct BCP 47 base tags, and the default must be supported. To use a shared `localization.json` file, decode its `languages` and `default` fields into `arc.LocalizationOptions` before constructing the builder. Arc does not read a file automatically.

By default Arc reads `Accept-Language`, including weights, exclusions, and the `*` wildcard. It does not use browser or Go best-fit matching. For example, `nb` matches `nb-NO` when it is the only eligible supported descendant. `fr-CA` does not match `fr-FR`. Other providers are opt-in: set `Providers` to an ordered list of `arc.AcceptLanguage`, `arc.QueryString` (`ui-culture`), or `arc.Cookie` (`.AspNetCore.Culture` in `c=en|uic=fr` format).

On an SSE or WebSocket handshake, a single valid `_cratisUiCulture` query value takes precedence over the providers and is not bound as a query argument. Ordinary requests and SSE subscription control routes don't use this hint. Hub subscriptions use the language selected on the connection handshake.

With localization enabled, Arc sets `Content-Language` on all responses and handshakes, including errors and raw `Handle` handlers. Enabling the header provider adds `Accept-Language` to `Vary`. Enabling the cookie provider adds `Cookie` to `Vary` and sets `Cache-Control: no-store, private` on all responses, including raw handlers, even when the cookie is missing or invalid.

## Render application messages

Read the selected tag with `arc.UILanguage(ctx)`. It returns an empty string when no language was set. Outside HTTP, derive a separate context for each recipient with `arc.WithUILanguage(ctx, recipientLanguage)`. It does not negotiate the tag or change the parent context.

Register application or language-pack catalogs before `Build`:

```go
err = b.AddCatalog(arc.MessageCatalog{
    "en": {"app.notice.saved": "Saved"},
    "fr": {"app.notice.saved": "Enregistré"},
})
```

After building, call `app.Message(ctx, "app.notice.saved")`. It uses the configured language policy among catalogs that contain the message, then tries the default. For example, `fr-CA` can fall back to `fr` and then the default. Without a policy, it looks up the context tag directly. It returns `(text, found)`. Use stable, namespaced message IDs. Registration copies the catalog and rejects duplicate IDs for the same language. Arc does not ship Go language packs or interpret template syntax.

## Validation and command feedback

On localized hosts, framework validation findings retain their English `message` and include `reason` and, where applicable, `reasonDetail` and `messageArguments`. An invalid query argument, for example, uses `malformedRequest` / `Arc.ArgumentType` with a named `field` argument. Clients can use these fields without parsing the English text.

Unlocalized hosts keep their prior framework findings both in process and on the wire. A missing read-model key stays `malformedRequest`; on a localized host it becomes `dependencyUnavailable` / `Arc.TargetKeyMissing`. Paging findings keep their unset in-process reason and default wire reason of `rule` unless you opt in. Setting a context language alone does not enable framework descriptors. Command authorization and exception envelopes keep their existing shape; clients select the generic command message from the result flags.

Application validators can set `validation.Result.MessageArguments` with named strings, booleans, or finite JSON numbers (integers must fit in the JavaScript safe integer range). Never include raw request values, secrets, or diagnostics in these arguments.
