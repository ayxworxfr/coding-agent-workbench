# Third-party notices

workbench is a control plane. It does not bundle the OpenCode kernel in the
repository; release archives download the pinned upstream binary and include its
license as `OPENCODE_LICENSE`.

## OpenCode

- Project: https://github.com/anomalyco/opencode
- Pinned release: `v2.4.4`
- License: MIT
- Release archives include the upstream `LICENSE` file. The container image
  copies the upstream license vendored at `third_party/opencode/LICENSE`.

## Go dependencies

The following modules are compiled into the `workbench` binary. Their license
texts are available in the corresponding module repositories and in the Go
module cache used to build the release.

| Module | License | Repository |
| --- | --- | --- |
| `github.com/larksuite/oapi-sdk-go/v3` | MIT | https://github.com/larksuite/oapi-sdk-go |
| `github.com/go-telegram-bot-api/telegram-bot-api/v5` | MIT | https://github.com/go-telegram-bot-api/telegram-bot-api |
| `modernc.org/sqlite` | BSD-3-Clause | https://gitlab.com/cznic/sqlite |
| `github.com/google/uuid` | BSD-3-Clause | https://github.com/google/uuid |
| `github.com/cenkalti/backoff/v4` | MIT | https://github.com/cenkalti/backoff |

Run `go list -m all` for the complete dependency graph.
