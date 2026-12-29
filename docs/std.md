# Adding a version

A newer upstream commit is a new version. Add its entry to [versions.json](../.config/versions.json) and attach its bundle to a draft release `v<version>`. Build the archive, save the claims of a real proof run and sign it offline with `rtly sign`. Then commit `signatures/` to main, publish the release from that commit, which makes the tag `v<version>`, and run the Publish package workflow on that tag. It refuses any other ref.

## With the standard library

A version can also pin the built standard library in `std.tar.zst`. It needs a new version, whose release stays a draft until the bundle and `std.tar.zst` are both attached.

Both machines are x86-64 Linux with AVX2, and need Go, gcc and Bazelisk installed as `bazel`. In order:

1. On a builder, build the file. `-version` is an already published version with the same `rattle`. It needs about 40 GB free.

   ```sh
   go run ./tools/stdcache build -rtly <rtly version> -version <version> -work <new folder>
   ```

2. Copy `std.tar.zst` and its record `std.json` to a second machine and check them there, as another user. It needs about 20 GB free.

   ```sh
   go run ./tools/stdcache check -std std.tar.zst -record std.json -work <folder>
   ```

3. Add the new version to `versions.json` with the record's `std` object. Build the archive with `-std std.tar.zst`, save the claims of a real proof run and sign it, as for any version. Commit these to main under `signatures/`, with `std-check.json` from the check's work folder as `signatures/<version>.std-check.json`.
4. Attach the bundle and `std.tar.zst` to the draft release `v<version>`, then publish the release from the commit of main that holds the signatures. This makes the tag.
5. Ask the hub's operator to copy the file to `files.rattlery.com`. The publish workflow checks that it is served with the pinned size.
6. Run the Publish package workflow on the tag `v<version>`. It refuses any other ref.
