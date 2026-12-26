# toolchain

The Rattle toolchain as the Rattlery package `github.com/rattlery/rattle-toolchain`. Go, Apache-2.0. Holds no binaries: a version table, the program that turns a verified bundle into the package archive, and the workflow that publishes it.

## Where things are

| Path | What |
| --- | --- |
| .config/versions.json | Each version with its upstream commit and the sha256 of its bundle, rattle and antt. |
| tools/mkpackage | Verifies a bundle against versions.json and writes the package archive and claims.json, the same bytes every time. `mkpackage std` compares two Bazel disk caches and packs the shared entries as std.tar.zst. |
| tools/stdcache | `build` makes std.tar.zst and its record on a builder. `check` wants every standard library action from it on a second machine and writes std-check.json. |
| .github/workflows/publish.yml | Builds the archive from the release asset and publishes it. |
| .config | Linter configs. |
| docs/std.md | Read before publishing a version that pins the standard library. |

## Commands

- `make gate` runs every check. The pre-push hook runs it.

## Hard rules

- Everything here is public from the first commit: no local paths, no private repo names, no private terms.
- Commit subjects are Conventional Commits.
- Never skip a hook and never point git at another hooks folder.
- Code carries almost no comments.
- Scripts are Go programs, never chains of shell.
- The owner key never sits in a secret. The archive hash is signed offline and the signature is committed.
- Every signature this project defines is post-quantum hybrid: Ed25519 with ML-DSA-65. There is no classical-only path.
