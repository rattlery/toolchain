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

[rtly](https://github.com/rattlery/rtly) is the package manager for [Rattle](https://github.com/anthropics/rattle), and [Rattlery](https://rattlery.dev) is its registry. This package is the Rattle toolchain on the registry: `rattle` and `antt` for x86-64 Linux with AVX2, built from one upstream commit. From 0.1.1 it also holds the Rattle Bazel workspace in `src/rattle`. `rtly toolchain install` (0.8.0 or newer) sets up a copy you can build from and prints the `local_path_override` line for it. Building from the official Rattle source stays the official route. This is the same build, made reproducible and signed, so rtly can fetch it like any other package and check it.

```sh
rtly toolchain install
```

To release a version, attach its bundle to the release `v<version>`, download the [source of its commit](https://github.com/anthropics/rattle) as a `.tar.gz`, run `go run ./tools/mkpackage -version <version> -bundle <bundle> -source <source> -out package.tar.gz`, put the claims of a real proof run in `signatures/<version>.claims.json`, sign offline with `rtly sign package.tar.gz --claims signatures/<version>.claims.json -o signatures/<version>.sig`, commit both and run the Publish package workflow.

Every version is pinned in [versions.json](.config/versions.json): the upstream commit, the sha256 of the build bundle, `rattle` and `antt`, and from 0.1.1 the sha256 of the files taken from the source. To check the bytes, download the bundle from this repo's release and the source of the commit, then run `go run ./tools/mkpackage -version 0.1.1 -bundle <bundle> -source <source> -out package.tar.gz` (0.1.0 takes no `-source`). It refuses a bundle or source that does not match the pinned hash and prints the hash of the package. That hash must equal the one in Rattlery's signed log, which rtly checks on every install.

[Docs](https://rattlery.dev/install) · [Why Rattlery](https://rattlery.dev/why) · [Security policy](.github/SECURITY.md)

The workspace is upstream's, without tests and examples (Rust test modules included). Of the compiler's own source it holds only the three public logics (`front_logic`, `backend_logic`, `logic`) and the `base`, `lemmas`, `limits` and `pool` libraries. It has no `build/checked`, so a build proves the standard library itself and `--define checked=take` does not work. It has one change: `con.rs` in antt's refiner is `constructors.rs`, since Windows reserves the name.

Licensed under Apache-2.0.
