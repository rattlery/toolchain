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

The install prints the `PATH` line for the compiler and the `local_path_override` line for Bazel. `rtly toolchain pin 0.1.2` keeps a project on one version.

## Proofs

Version 0.1.2 has 6,166 of 6,177 listed properties proved, with no axioms. Many of them assume modules of `core` and `alloc` that are marked unproved. `std` has such modules as well.

The [package page](https://rattlery.dev/packages/github.com/rattlery/rattle-toolchain) lists every property and Rattlery's re-check of them.

## Versions

[versions.json](.config/versions.json) pins each version to one upstream commit. It holds the sha256 of the build bundle, `rattle`, `antt` and, from 0.1.1, the files taken from the source.

From 0.1.2 the workspace also holds the three public logics, the `base`, `lemmas`, `limits` and `pool` libraries, and Rattle's own examples.

A newer upstream commit is a new version. Add its entry and attach its bundle to the release `v<version>`. Build the archive, save the claims of a real proof run and sign it offline with `rtly sign`. Then commit `signatures/` and run the Publish package workflow.

A version can also pin the built standard library. A std file needs a new version, whose release stays a draft until the bundle and `std.tar.zst` are both attached.

Both machines are x86-64 Linux with AVX2, and need Go, gcc and Bazelisk installed as `bazel`. In order:

1. On a builder, build the file. `-version` is an already published version with the same `rattle`. It needs about 40 GB free.

   ```sh
   go run ./tools/stdcache build -rtly <rtly version> -version <version> -work <new folder>
   ```

2. Copy `std.tar.zst` and its record `std.json` to a second machine and check them there, as another user. It needs about 20 GB free.

   ```sh
   go run ./tools/stdcache check -std std.tar.zst -record std.json -work <folder>
   ```

3. Add the new entry with the record's `std` object, and commit `std-check.json` from the check's work folder as `signatures/<version>.std-check.json`, beside the claims and the signature.
4. Attach the bundle and `std.tar.zst` to the draft release `v<version>`, then publish the release.
5. Ask the hub's operator to copy the file to `files.rattlery.com`. The publish workflow checks that it is served with the pinned size.
6. Run the Publish package workflow.

## Verify

Rebuild the newest version and compare the hash. This needs git, curl, jq and Go, and no Rattle build:

```sh
git clone https://github.com/rattlery/toolchain && cd toolchain
index=$(curl -fsSL https://files.rattlery.com/index/github.com/rattlery/rattle-toolchain)
version=$(echo "$index" | jq -r .vers | sort -V | tail -n 1)
git checkout "v$version"
pin() { jq -r --arg v "$version" ".versions[] | select(.version == \$v).$1" .config/versions.json; }
curl -fsSLO "https://github.com/rattlery/toolchain/releases/download/v$version/$(pin bundle)"
curl -fsSL -o source.tar.gz "https://github.com/anthropics/rattle/archive/$(pin commit).tar.gz"
std=
if [ "$(pin std)" != null ]; then
  std=std.tar.zst
  curl -fsSLO "https://github.com/rattlery/toolchain/releases/download/v$version/$std"
fi
go run ./tools/mkpackage -version "$version" -bundle "$(pin bundle)" -source source.tar.gz ${std:+-std "$std"} -out package.tar.gz
echo "$index" | jq -r --arg v "$version" 'select(.vers == $v).sha256'
```

The last two lines of output are the same hash. One is what you built. The other is in Rattlery's signed log, which rtly checks on every install. The workspace is upstream's without tests and examples, with `con.rs` in antt's refiner named `constructors.rs` since Windows reserves the name. A build with it proves the standard library itself, so leave out `--define checked=take`.

[Docs](https://rattlery.dev/install) · [Why Rattlery](https://rattlery.dev/why) · [Security policy](.github/SECURITY.md)

Licensed under Apache-2.0.
