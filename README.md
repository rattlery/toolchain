<!-- markdownlint-disable MD033 -- centred header needs inline HTML -->
<h1 align="center">
  <img src=".github/logo.svg" width="72" alt="Rattlery"><br>
  toolchain
</h1>

<p align="center">The Rattle toolchain as a Rattlery package: the official build of rattle and antt, reproducible and signed, installed with one command.</p>

<p align="center">
  <a href="https://github.com/rattlery/toolchain/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/rattlery/toolchain/ci.yml?branch=main&style=flat&label=CI"></a>
  <a href="https://github.com/rattlery/toolchain/releases"><img alt="Release" src="https://img.shields.io/github/v/tag/rattlery/toolchain?style=flat&label=release"></a>
  <a href="LICENSE"><img alt="Licence" src="https://img.shields.io/badge/licence-Apache--2.0-blue?style=flat"></a>
  <a href="https://rattlery.dev"><img alt="rattlery.dev" src="https://img.shields.io/badge/rattlery.dev-open-15231D?style=flat"></a>
</p>

[rtly](https://github.com/rattlery/rtly) is the package manager for [Rattle](https://github.com/anthropics/rattle), and [Rattlery](https://rattlery.dev) is its registry. This package is the Rattle toolchain on the registry: `rattle` and `antt` for x86-64 Linux with AVX2, built from one upstream commit. Building from the official Rattle source stays the official route. This is the same build, made reproducible and signed, so rtly can fetch it like any other package and check it.

```sh
rtly toolchain install
```

To release a version, attach its bundle to the release `v<version>`, run `go run ./tools/mkpackage -version <version> -bundle <bundle> -out package.tar.gz`, sign the archive and the `claims.json` beside it offline with `rtly sign package.tar.gz -o signatures/<version>.sig`, commit the signature and run the Publish package workflow.

Every version is pinned in [versions.json](.config/versions.json): the upstream commit and the sha256 of the build bundle, `rattle` and `antt`. To check the bytes, download the bundle from this repo's release, then run `go run ./tools/mkpackage -version 0.1.0 -bundle <bundle> -out package.tar.gz`. It refuses a bundle that does not match the pinned hash and prints the hash of the package. That hash must equal the one in Rattlery's signed log, which rtly checks on every install.

[Docs](https://rattlery.dev/install) · [Why Rattlery](https://rattlery.dev/why) · [Security policy](.github/SECURITY.md)

Licensed under Apache-2.0.
