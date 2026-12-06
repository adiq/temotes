# Licenses of dependencies

temotes is licensed under [AGPL-3.0-or-later](LICENSE). The release binary and
Docker image also contain the third-party Go modules below (direct and
indirect), the Go standard library and runtime
([BSD-3-Clause](https://go.dev/LICENSE)), and in the image the Debian files of
[distroless/static](https://github.com/GoogleContainerTools/distroless)
(CA certificates, time zone data, `/etc/passwd`).

The list covers exactly the modules compiled into `cmd/temotes`
(`go version -m temotes`). Modules in `go.mod` used only by tests
(`github.com/alicebob/miniredis/v2`, `github.com/yuin/gopher-lua`) are not
distributed and are not listed. Licenses were read from each module's
`LICENSE` file at the listed version.

| Module | Version | License |
|---|---|---|
| [github.com/beorn7/perks](https://github.com/beorn7/perks) | v1.0.1 | [MIT](https://github.com/beorn7/perks/blob/v1.0.1/LICENSE) |
| [github.com/cespare/xxhash/v2](https://github.com/cespare/xxhash) | v2.3.0 | [MIT](https://github.com/cespare/xxhash/blob/v2.3.0/LICENSE.txt) |
| [github.com/danielgtaylor/huma/v2](https://github.com/danielgtaylor/huma) | v2.41.0 | [MIT](https://github.com/danielgtaylor/huma/blob/v2.41.0/LICENSE.md) |
| [github.com/klauspost/compress](https://github.com/klauspost/compress) | v1.20.5 | [BSD-3-Clause](https://github.com/klauspost/compress/blob/v1.20.5/LICENSE); the bundled `zstd/internal/xxhash` is MIT. (Other sub-packages under Apache-2.0 or MIT, such as `gzhttp`, are not compiled in.) |
| [github.com/maypok86/otter/v2](https://github.com/maypok86/otter) | v2.4.0 | [Apache-2.0](https://github.com/maypok86/otter/blob/v2.4.0/LICENSE) |
| [github.com/munnerz/goautoneg](https://github.com/munnerz/goautoneg) | v0.0.0-20191010083416-a7dc8b61c822 | [BSD-3-Clause](https://github.com/munnerz/goautoneg/blob/a7dc8b61c822/LICENSE) |
| [github.com/prometheus/client_golang](https://github.com/prometheus/client_golang) | v1.25.0 | [Apache-2.0](https://github.com/prometheus/client_golang/blob/v1.25.0/LICENSE) (with [NOTICE](https://github.com/prometheus/client_golang/blob/v1.25.0/NOTICE)) |
| [github.com/prometheus/client_model](https://github.com/prometheus/client_model) | v0.6.3 | [Apache-2.0](https://github.com/prometheus/client_model/blob/v0.6.3/LICENSE) (with [NOTICE](https://github.com/prometheus/client_model/blob/v0.6.3/NOTICE)) |
| [github.com/prometheus/common](https://github.com/prometheus/common) | v0.72.0 | [Apache-2.0](https://github.com/prometheus/common/blob/v0.72.0/LICENSE) (with [NOTICE](https://github.com/prometheus/common/blob/v0.72.0/NOTICE)) |
| [github.com/prometheus/procfs](https://github.com/prometheus/procfs) | v0.22.0 | [Apache-2.0](https://github.com/prometheus/procfs/blob/v0.22.0/LICENSE) (with [NOTICE](https://github.com/prometheus/procfs/blob/v0.22.0/NOTICE)) |
| [github.com/redis/rueidis](https://github.com/redis/rueidis) | v1.0.80 | [Apache-2.0](https://github.com/redis/rueidis/blob/v1.0.80/LICENSE) (with [NOTICE](https://github.com/redis/rueidis/blob/v1.0.80/NOTICE)) |
| [golang.org/x/sync](https://cs.opensource.google/go/x/sync) | v0.25.0 | [BSD-3-Clause](https://cs.opensource.google/go/x/sync/+/refs/tags/v0.25.0:LICENSE) |
| [golang.org/x/sys](https://cs.opensource.google/go/x/sys) | v0.50.0 | [BSD-3-Clause](https://cs.opensource.google/go/x/sys/+/refs/tags/v0.50.0:LICENSE) |
| [google.golang.org/protobuf](https://github.com/protocolbuffers/protobuf-go) | v1.36.12 | [BSD-3-Clause](https://github.com/protocolbuffers/protobuf-go/blob/v1.36.12/LICENSE) |

All of these licenses are compatible with distribution under the AGPL-3.0.
Apache-2.0 modules that ship a NOTICE file require that notice to be preserved
when redistributing; the NOTICE files are linked above.

To regenerate: build the binary, list its modules with
`go version -m temotes`, and read each module's license from
`$(go env GOMODCACHE)/<module>@<version>/`.
