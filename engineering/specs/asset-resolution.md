# Public configuration and assets

**Date**: 2026-12-06

**Status**: implemented

---

## Overview

Independent Go applications can import `github.com/kybernata/ky/asset`, `/assets`
and `/config` without importing the runtime, TUI or any `internal` package. These
are initial public APIs in Ky's existing module; pin a tested Ky revision.

These services can be used without launching an agent or calling a model.
The public [`app` boundary](application-composition.md) assembles the existing runtime/TUI,
applies this configuration in Ky's executable, and integrates per-run prompt
composition, provenance, private tools and change notices. It is a foreground
application entry point, not a public engine/store or headless control SDK.

**Related Documents**:

- [Configuration merge and application precedence](configuration.md)
- [Provider-owned models and budgets](provider-models.md)
- [Public application composition](application-composition.md)
- [Application registry](application-registry.md)

---

## Assemble Xy defaults

Embed an application-owned directory containing any private assets. Pass a
filesystem rooted at that directory (use `fs.Sub` if needed):

```go
import (
    "embed"

    "github.com/kybernata/ky/asset"
    "github.com/kybernata/ky/assets"
    "github.com/kybernata/ky/config"
)

//go:embed config.default.yaml prompts company
var private embed.FS

func load() (*asset.Resolver, *config.Config, error) {
    resolver, err := asset.New(asset.Options{
        Name: "xy",
        Embedded: []asset.Layer{
            {Name: "xy", FS: private},
            {Name: "ky", FS: assets.FS},
        },
    })
    if err != nil {
        return nil, nil, err
    }
    settings, err := config.Load(resolver)
    return resolver, settings, err
}
```

An Xy `config.default.yaml` can contain:

```yaml
base_url: ""
model: ""
key_env: XY_API_KEY
max_output: 0
messaging_port: ""
system_prompt: prompts/system.md
company:
  policy: company/policy.md
```

The application can decode common settings with `cfg.Settings()` and its private
sections with `cfg.Decode(&applicationSettings)`. Unknown sections are retained;
Common scalar settings require strings, except `max_output`, a nonnegative integer;
`model_budgets` is a mapping described in
[per-model budgets](provider-models.md#per-model-budgets). The merge of these
files is described in [configuration merge](configuration.md).
Configuration names a credential variable; the service never reads its value.
An Xy application inheriting Ky's default file also inherits `KY_API_KEY`; provide
an Xy default file to select another variable.

## Per-file asset resolution

`resolver.Read("company/policy.md")` selects the first available file:

1. `$XDG_CONFIG_HOME/xy/company/policy.md`, falling back to
   `~/.config/xy/company/policy.md` on Linux when XDG configuration is unset.
2. Optional `Options.ShareDir`, an explicitly supplied installed asset root such
   as `/usr/share/xy/assets`. No executable-prefix guessing is performed.
3. The first embedded layer containing that file, in constructor order.

`Options.ConfigHome` overrides the config-home root, not the namespace directory.
Both explicit roots must be absolute. Other operating systems use
`os.UserConfigDir`. Namespaces are explicit single path components, not mutable
globals or derived from executable names. Xy never implicitly reads Ky's user or
share directories. Disk symlinks use ordinary filesystem semantics; the resolver
is not a sandbox or an access grant.

Every successful read returns `Asset{Bytes, Source, Path}`. Sources are `user`,
`share` or `embedded:<layer name>`. Names must be slash-relative paths without
`.`/`..` components or backslashes. Private filenames need no registration.
Only missing files fall through. Other read errors stop resolution and identify
the origin; malformed selected content is the consumer's error to report, not a
reason to silently switch sources. Nothing is installed or written on startup.

Overrides replace a **whole file**, not an entire tree. A private prompt can
override Ky's prompt while unrelated Ky defaults remain available. This also
means a private `config.default.yaml` replaces the entire public default file;
include the common defaults you intend to retain. `ReadDefault` bypasses user
files; `ReadOverride` reads only the user tree and reports an absent file with
`found == false` and no error. These enable other asset-consuming services too.

## Prompt rendering belongs to the consumer

`assets.FS` includes `prompts/system.md`, a Go `text/template` using `AppName` and
`Directory`. Use `Option("missingkey=error")` and supply the intended conversation
directory, not the launch directory on resume. The resolver returns bytes; it
does not render templates, interpolate environment variables, or execute code.
An application may use the same service for non-template files.

The application integration resolves/renders current prompt assets at the
start of each work run, keeping the text fixed through tool continuations and
refreshing on the next run, including after resume. Reopening history performs no
inference. Old prompt captures remain evidence rather than extra system messages.
The [`app` contract](application-composition.md) carries rendered text and source/path metadata
into append-only prompt captures; the asset resolver itself still only reads bytes.

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-06 | Initial version |
