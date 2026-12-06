# Contributing

Thanks for helping. Issues and pull requests are welcome.

## Before you open a pull request

```sh
make fmt test lint
make openapi   # only if you changed the v2 API; commit web/openapi/v2.yaml
```

CI runs the same checks (plus govulncheck and a Docker build) and fails on any
difference, including an out-of-date `web/openapi/v2.yaml`.

## Ground rules

- **`/v1` is frozen.** Its paths, status codes and JSON bytes must not change;
  the golden files in `testdata/golden/v1/` are the contract. New features go
  into `/v2`.
- **No network in tests.** Record upstream responses as fixtures under
  `testdata/upstream/<provider>/` and serve them from an `httptest.Server`.
- **Keep dependencies few.** Every new module ends up in the binary and in
  [LICENSE_OF_DEPENDENCIES.md](LICENSE_OF_DEPENDENCIES.md); update that file
  when `go.mod` changes what is compiled in.
- New emote providers: follow [docs/adding-a-provider.md](docs/adding-a-provider.md).

By contributing you agree that your contribution is licensed under the
project's license, [AGPL-3.0-or-later](LICENSE).
