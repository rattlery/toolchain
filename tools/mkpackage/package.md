# Rattle toolchain

Anthropic's Rattle compiler, built by Rattlery from the upstream source. You get `rattle`, `antt` and the Bazel workspace with the standard library. It runs on x86-64 Linux with AVX2.

With [rtly](https://rattlery.dev/install) installed, one command fetches it:

```sh
rtly toolchain install
```

rtly checks the download against Rattlery's signed log. Then it prints the `PATH` line for the compiler, and a line for `MODULE.bazel` if Bazel needs one. To keep a project on one version, run `rtly toolchain pin` with the version number.

## Standard library

In a Bazel project, `rtly toolchain std` downloads the standard library already built and proved, so your machine doesn't have to prove it. You take Rattlery's proofs of it on trust. Your own code is still proved on your machine. `rtly toolchain std off` undoes it. If a version has no built library, the command says so.

## Source

The [toolchain repository](https://github.com/rattlery/toolchain) shows how this package is put together and how to rebuild it.
