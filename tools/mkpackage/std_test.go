package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"
)

const stdOutput = "bazel-out/k8-fastbuild/bin/external/rattle+/library/std/"

func put(t *testing.T, root, kind, key string, data []byte) {
	t.Helper()

	name := filepath.Join(root, filepath.FromSlash(entryPath(kind, key)))

	err := os.MkdirAll(filepath.Dir(name), 0o750)
	if err == nil {
		err = os.WriteFile(name, data, 0o600)
	}

	if err != nil {
		t.Fatal(err)
	}
}

func part(number protowire.Number, data []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, number, protowire.BytesType), data)
}

func blob(t *testing.T, root, body string) []byte {
	t.Helper()

	sum := sha256.Sum256([]byte(body))
	key := hex.EncodeToString(sum[:])
	put(t, root, casDir, key, []byte(body))

	size := protowire.AppendTag(nil, digestSize, protowire.VarintType)

	return append(part(digestHash, []byte(key)), protowire.AppendVarint(size, uint64(len(body)))...)
}

func actionKey(name string) string { return strings.TrimPrefix(sha(name), "sha256:") }

// entry writes one action with one output file, as a build would.
func entry(t *testing.T, root, name, output, body, timing string) {
	t.Helper()

	file := append(part(outputPath, []byte(output)), part(fileDigest, blob(t, root, body))...)
	result := append(part(resultFile, file), part(9, []byte(timing))...)
	put(t, root, acDir, actionKey(name), result)
}

func folderEntry(t *testing.T, root, name, output, body string) {
	t.Helper()

	node := part(fileDigest, blob(t, root, body))
	tree := part(treeRoot, part(directoryFile, node))
	folder := append(
		part(outputPath, []byte(output)),
		part(folderTree, blob(t, root, string(tree)))...)
	put(t, root, acDir, actionKey(name), part(resultFolder, folder))
}

// cache is a build of two shared actions and one of the user's own.
func cache(t *testing.T, timing string) string {
	t.Helper()

	root := t.TempDir()
	entry(t, root, "std", stdOutput+"std.rti", "interface", timing)
	folderEntry(t, root, "logic", stdOutput+"logic", "theorem")
	entry(t, root, "own", "bazel-out/k8-fastbuild/bin/demo.rti", "mine "+timing, timing)

	return root
}

type made struct{ out, printed string }

func makeStd(t *testing.T, first, second string) (made, error) {
	t.Helper()

	out := filepath.Join(t.TempDir(), "std.tar.zst")

	var stdout bytes.Buffer

	err := run(
		[]string{stdFlag, "-first", first, "-second", second, "--out", out, "-actions", "2"},
		&stdout,
	)

	return made{out: out, printed: stdout.String()}, err
}

func members(t *testing.T, name string) []string {
	t.Helper()

	data, err := os.ReadFile(name) //nolint:gosec // a file of this test
	if err != nil {
		t.Fatal(err)
	}

	unzip, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer unzip.Close()

	var names []string

	reader := tar.NewReader(unzip)

	for {
		head, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return names
		}

		if err != nil {
			t.Fatal(err)
		}

		if head.ModTime.Unix() != 0 || head.Mode != fileMode || head.Typeflag != tar.TypeReg {
			t.Fatalf("unstable header: %+v", head)
		}

		names = append(names, head.Name)
	}
}

func TestStdIsTheSameEveryTime(t *testing.T) {
	t.Parallel()

	first, second := cache(t, "1s"), cache(t, "2s")

	got, err := makeStd(t, first, second)
	if err != nil {
		t.Fatal(err)
	}

	again, err := makeStd(t, first, second)
	if err != nil {
		t.Fatal(err)
	}

	one, err := hashSized(got.out)
	if err != nil {
		t.Fatal(err)
	}

	two, err := hashSized(again.out)
	if err != nil {
		t.Fatal(err)
	}

	info := pinnedBy(t, got)
	if *one != *two || info.SHA256 != one.SHA256 || info.Size != one.Size {
		t.Fatalf("%+v, %+v, %+v", one, two, info)
	}
}

func pinnedBy(t *testing.T, got made) *stdInfo {
	t.Helper()

	info := new(stdInfo)

	err := json.Unmarshal([]byte(got.printed), info)
	if err != nil {
		t.Fatal(err)
	}

	return info
}

func TestStdHoldsOnlySharedEntries(t *testing.T) {
	t.Parallel()

	first := cache(t, "1s")

	got, err := makeStd(t, first, cache(t, "2s"))
	if err != nil {
		t.Fatal(err)
	}

	names := members(t, got.out)
	total := int64(0)

	for _, name := range names {
		stat, err := os.Stat(filepath.Join(first, name))
		if err != nil {
			t.Fatal(err)
		}

		total += stat.Size()
	}

	// Two actions, the interface, the tree and the file in it.
	if len(names) != 5 || !slices.IsSorted(names) || pinnedBy(t, got).UnpackedSize != total ||
		slices.Contains(names, entryPath(acDir, actionKey("own"))) {
		t.Fatalf("%v, %+v", names, pinnedBy(t, got))
	}
}

func TestStdRefused(t *testing.T) {
	t.Parallel()

	for name, spoil := range map[string]func(t *testing.T, root string){
		"another digest": func(t *testing.T, root string) {
			t.Helper()
			entry(t, root, "std", stdOutput+"std.rti", "other", "1s")
		},
		"another key": func(t *testing.T, root string) {
			t.Helper()
			entry(t, root, "extra", stdOutput+"extra.rti", "extra", "1s")
		},
		"entry partly the user's": func(t *testing.T, root string) {
			t.Helper()

			file := func(output string) []byte {
				return part(resultFile, append(
					part(outputPath, []byte(output)), part(fileDigest, blob(t, root, "x"))...,
				))
			}
			put(t, root, acDir, actionKey("std"), append(file(stdOutput+"a"), file("bazel-out/x/bin/b")...))
		},
		"file unlike its name": func(t *testing.T, root string) {
			t.Helper()
			put(t, root, casDir, actionKey("interface"), []byte("tampered!"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first, second := cache(t, "1s"), cache(t, "1s")
			spoil(t, first)

			got, err := makeStd(t, first, second)
			if !errors.Is(err, ErrStd) {
				t.Fatalf("got %v, want ErrStd", err)
			}

			left, globErr := filepath.Glob(filepath.Join(filepath.Dir(got.out), "*"))
			if globErr != nil || len(left) != 0 {
				t.Fatalf("left behind: %v, %v", left, globErr)
			}
		})
	}
}

func TestStdWrongCountRefused(t *testing.T) {
	t.Parallel()

	root := cache(t, "1s")
	out := filepath.Join(t.TempDir(), "std.tar.zst")

	err := run([]string{stdFlag, "-first", root, "-second", root, "--out", out}, io.Discard)

	_, statErr := os.Stat(out)
	if !errors.Is(err, ErrStd) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("got %v and %v", err, statErr)
	}
}

func TestStdPinnedInToolchainJSON(t *testing.T) {
	t.Parallel()

	got, err := makeStd(t, cache(t, "1s"), cache(t, "1s"))
	if err != nil {
		t.Fatal(err)
	}

	fix := fixtureFor(t, fakeMembers())

	fix.rel.Std = pinnedBy(t, got)

	packed, err := build(fix.rel, fix.bundle, "")
	if err != nil {
		t.Fatal(err)
	}

	var info toolchainInfo

	err = json.Unmarshal([]byte(unpackFiles(t, packed.data)[toolchainFile]), &info)
	if err != nil {
		t.Fatal(err)
	}

	if info.Std == nil || *info.Std != *fix.rel.Std {
		t.Fatalf("toolchain.json says %+v", info.Std)
	}

	err = checkStd(fix.rel.Std, got.out)
	if err != nil {
		t.Fatal(err)
	}

	for _, pinned := range []*stdInfo{nil, {SHA256: sha("other"), Size: fix.rel.Std.Size, UnpackedSize: 0}} {
		err = checkStd(pinned, got.out)
		if !errors.Is(err, ErrStd) {
			t.Fatalf("got %v, want ErrStd", err)
		}
	}
}
