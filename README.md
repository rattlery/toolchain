<!-- markdownlint-disable MD033 -- centred header needs inline HTML -->
<h1 align="center">
  <img src=".github/logo.svg" width="72" alt="Rattlery"><br>
  toolchain
</h1>

<p align="center">The Rattle toolchain as a Rattlery package: rattle and antt built from Anthropic's source, reproducible and signed, installed with one command.</p>

<p align="center">
  <a href="https://github.com/rattlery/toolchain/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/rattlery/toolchain/ci.yml?branch=main&style=flat&label=CI"></a>
  <a href="https://github.com/rattlery/toolchain/releases"><img alt="Release" src="https://img.shields.io/github/v/tag/rattlery/toolchain?style=flat&label=release"></a>
  <a href="LICENSE"><img alt="Licence" src="https://img.shields.io/badge/licence-Apache--2.0-blue?style=flat"></a>
  <a href="https://rattlery.dev"><img alt="rattlery.dev" src="https://img.shields.io/badge/rattlery.dev-open-15231D?style=flat"></a>
</p>

[rtly](https://github.com/rattlery/rtly) is the package manager for [Rattle](https://github.com/anthropics/rattle), like pip, uv or cargo, and [Rattlery](https://rattlery.dev) is its registry. `github.com/rattlery/rattle-toolchain` is the compiler on that registry: `rattle`, `antt` and the Bazel workspace with the standard library. It runs on x86-64 Linux with AVX2.

```sh
curl -fsSL https://rattlery.dev/install.sh | sh
rtly toolchain install
```

The install prints the `PATH` line for the compiler and the `local_path_override` line for Bazel. `rtly toolchain pin 0.1.1` keeps a project on one version.

## Proofs

Version 0.1.1 lists 5,990 properties of the standard library. 5,983 are proved and 7 are assumed, with no axioms. 2,280 stand on their own. The rest assume modules of `core`, and most of those `alloc` too, that are marked unproved. `std` has such modules as well.

The [package page](https://rattlery.dev/packages/github.com/rattlery/rattle-toolchain) lists every property and Rattlery's re-check of them.

## Versions

[versions.json](.config/versions.json) pins each version to one upstream commit. It holds the sha256 of the build bundle, `rattle`, `antt` and, from 0.1.1, the files taken from the source.

From 0.1.2 the workspace also holds the three public logics, the `base`, `lemmas`, `limits` and `pool` libraries, and Rattle's own examples.

A newer upstream commit is a new version. Add its entry and attach its bundle to the release `v<version>`. Build the archive, save the claims of a real proof run and sign it offline with `rtly sign`. Then commit `signatures/` and run the Publish package workflow.

## Verify

Rebuild version 0.1.1 with Go and compare the hash. It was published under the short name `rattlery/rattle-toolchain`, so build it from the commit that used that name:

```sh
git clone https://github.com/rattlery/toolchain && cd toolchain && git checkout e1bdbe3
curl -fsSLO https://github.com/rattlery/toolchain/releases/download/v0.1.1/rattle-toolchain-3237c1496bb7-x86_64-linux.tar.zst
curl -fsSL -o source.tar.gz https://github.com/anthropics/rattle/archive/3237c1496bb7566637d2bacf51c67d8c984d4e56.tar.gz
go run ./tools/mkpackage -version 0.1.1 -bundle rattle-toolchain-*.tar.zst -source source.tar.gz -out package.tar.gz
curl -fsSL https://files.rattlery.com/index/github.com/rattlery/rattle-toolchain
```

The printed hash equals the `sha256` of 0.1.1 in the index, the one in Rattlery's signed log that rtly checks on every install. The workspace is upstream's without tests and examples, with `con.rs` in antt's refiner named `constructors.rs` since Windows reserves the name. A build with it proves the standard library itself, so leave out `--define checked=take`.

[Docs](https://rattlery.dev/install) · [Why Rattlery](https://rattlery.dev/why) · [Security policy](.github/SECURITY.md)

Licensed under Apache-2.0.
