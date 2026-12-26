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
	"maps"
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

func varint(number protowire.Number, value uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, number, protowire.VarintType), value)
}

// times is the execution metadata, with a start that differs from build to build.
func times(timing string) []byte {
	return part(resultMetadata, part(7, varint(stampSeconds, uint64(timing[0]))))
}

func builtBy(t *testing.T, root, id string) {
	t.Helper()

	name := filepath.Join(root, invocationFile)

	err := os.WriteFile(name, []byte(id+"\n"), 0o600) //nolint:gosec // a folder of this test
	if err != nil {
		t.Fatal(err)
	}
}

func actionKey(name string) string { return strings.TrimPrefix(sha(name), "sha256:") }

// entry writes one action with one output file, as a build would.
func entry(t *testing.T, root, name, output, body, timing string) {
	t.Helper()

	file := append(part(outputPath, []byte(output)), part(fileDigest, blob(t, root, body))...)
	silent := append(part(digestHash, []byte(emptyHash)), varint(digestSize, 0)...)
	result := slices.Concat(
		part(
			resultFile,
			file,
		),
		part(resultStdout, silent),
		part(resultStderr, silent),
		times(timing),
	)
	put(t, root, acDir, actionKey(name), result)
}

func folderEntry(t *testing.T, root, name, output, body string) {
	t.Helper()

	node := named("theorem", blob(t, root, body))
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
	sum := actionKey(root)
	builtBy(t, root, sum[:8]+"-"+sum[8:12]+"-"+sum[12:16]+"-"+sum[16:20]+"-"+sum[20:32])
	entry(t, root, "std", stdOutput+"std.rti", "interface", timing)
	folderEntry(t, root, "logic", stdOutput+"logic", "theorem")
	entry(t, root, "own", "bazel-out/k8-fastbuild/bin/demo.rti", "mine "+timing, timing)

	return root
}

const (
	firstArg  = "-first"
	secondArg = "-second"
	outArg    = "-out"
)

type made struct{ out, printed string }

func makeStd(t *testing.T, first, second string) (made, error) {
	t.Helper()

	out := filepath.Join(t.TempDir(), "std.tar.zst")

	var stdout bytes.Buffer

	err := run(
		[]string{stdFlag, firstArg, first, secondArg, second, "--out", out, "-actions", "2"},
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

func TestStdLeavesOutWhenAndWhereItRan(t *testing.T) {
	t.Parallel()

	var files [2][]byte

	for idx, timing := range []string{"1s", "2s"} {
		got, err := makeStd(t, cache(t, timing), cache(t, timing))
		if err != nil {
			t.Fatal(err)
		}

		files[idx], err = os.ReadFile(got.out)
		if err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(files[0], files[1]) {
		t.Fatal("inputs that differ only in execution_metadata gave other bytes")
	}
}

func TestStdPinnedMustBeNamed(t *testing.T) {
	t.Parallel()

	rel := pinned(t).rel

	err := checkStd(rel, "")
	if !errors.Is(err, ErrStd) {
		t.Fatalf("got %v, want ErrStd", err)
	}
}

func TestStdFileWithABlobTooManyOrTooFewRefused(t *testing.T) {
	t.Parallel()

	root := cache(t, "1s")

	shared, err := compareBuilds(root, cache(t, "1s"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	blob(t, root, "stray")

	stray := entryPath(casDir, actionKey("stray"))
	compiler := entryPath(casDir, actionKey("interface"))

	for what, files := range map[string][]string{
		"unnamed": slices.Sorted(slices.Values(append(slices.Clone(shared.files), stray))),
		"missing": slices.DeleteFunc(slices.Clone(shared.files), func(name string) bool {
			return strings.HasPrefix(name, casDir) && name != compiler
		}),
	} {
		out := filepath.Join(t.TempDir(), "std.tar.zst")

		var packed bytes.Buffer

		total, err := packStd(root, files, &packed)
		if err == nil {
			err = os.WriteFile(out, packed.Bytes(), 0o600)
		}

		if err != nil {
			t.Fatal(err)
		}

		rel := new(release)
		rel.RattleSHA256 = sha("interface")

		rel.Std, err = hashSized(out)
		if err != nil {
			t.Fatal(err)
		}

		rel.Std.UnpackedSize = total

		err = checkStd(rel, out)
		if !errors.Is(err, ErrStd) {
			t.Errorf("%s: got %v, want ErrStd", what, err)
		}
	}
}

func pinnedBy(t *testing.T, got made) *stdInfo {
	t.Helper()

	info := new(stdInfo)

	_, object, _ := strings.Cut(got.printed, "\n")

	err := json.Unmarshal([]byte(object), info)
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
		data, err := os.ReadFile(filepath.Join(first, name)) //nolint:gosec // a file of this test
		if err == nil && strings.HasPrefix(name, acDir) {
			data, err = dropMetadata(data)
		}

		if err != nil {
			t.Fatal(err)
		}

		total += int64(len(data))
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

	first, second := cache(t, "1s"), cache(t, "1s")
	out := filepath.Join(t.TempDir(), "std.tar.zst")

	err := run([]string{stdFlag, firstArg, first, secondArg, second, "--out", out}, io.Discard)

	_, statErr := os.Stat(out)
	if !errors.Is(err, ErrStd) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("got %v and %v", err, statErr)
	}
}

type versioned struct {
	rel *release
	out string
}

// pinned is a std file and the version that pins it, whose compiler is the file "interface".
func pinned(t *testing.T) versioned {
	t.Helper()

	got, err := makeStd(t, cache(t, "1s"), cache(t, "1s"))
	if err != nil {
		t.Fatal(err)
	}

	rel := new(release)
	rel.RattleSHA256 = sha("interface")
	rel.Std = pinnedBy(t, got)

	return versioned{rel: rel, out: got.out}
}

func TestStdPinnedInToolchainJSON(t *testing.T) {
	t.Parallel()

	rel := pinned(t).rel
	fix := fixtureFor(t, fakeMembers())
	fix.rel.Std = rel.Std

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
}

func TestStdCheckedAgainstTheVersion(t *testing.T) {
	t.Parallel()

	made := pinned(t)
	rel, out := made.rel, made.out

	err := checkStd(rel, out)
	if err != nil {
		t.Fatal(err)
	}

	for name, spoil := range map[string]func(rel *release){
		"no std pinned":  func(rel *release) { rel.Std = nil },
		"another file":   func(rel *release) { rel.Std.SHA256 = sha("other") },
		"other compiler": func(rel *release) { rel.RattleSHA256 = sha("newer rattle") },
		"unpacked size":  func(rel *release) { rel.Std.UnpackedSize = 1 },
	} {
		wrong, std := *rel, *rel.Std
		wrong.Std = &std
		spoil(&wrong)

		err = checkStd(&wrong, out)
		if !errors.Is(err, ErrStd) {
			t.Errorf("%s: got %v, want ErrStd", name, err)
		}
	}
}

// output is one output file of the shared action "std", with fields added to it.
func output(t *testing.T, root string, extra ...[]byte) []byte {
	t.Helper()

	file := append(
		part(outputPath, []byte(stdOutput+"std.rti")),
		part(fileDigest, blob(t, root, "interface"))...)

	return part(resultFile, append(file, slices.Concat(extra...)...))
}

func named(name string, data []byte) []byte {
	return append(part(nodeName, []byte(name)), part(nodeDigest, data)...)
}

func digestOf(body string, size uint64) []byte {
	return append(part(digestHash, []byte(actionKey(body))), varint(digestSize, size)...)
}

// Parts of an entry that no successful shared build writes.
func unexpectedParts() map[string]func(t *testing.T, root string) []byte {
	return map[string]func(t *testing.T, root string) []byte{
		"a path listed twice": func(t *testing.T, root string) []byte {
			t.Helper()

			return append(output(t, root), output(t, root)...)
		},
		"inline bytes": func(t *testing.T, root string) []byte {
			t.Helper()

			return output(t, root, part(5, []byte("interface")))
		},
		"a log": func(t *testing.T, root string) []byte {
			t.Helper()

			return append(output(t, root), part(8, blob(t, root, "/home/x/first"))...)
		},
		"a host name": func(t *testing.T, root string) []byte {
			t.Helper()

			return append(output(t, root), part(resultMetadata, part(1, []byte("builder-7")))...)
		},
		"an unknown field": func(t *testing.T, root string) []byte {
			t.Helper()

			return append(output(t, root), part(15, []byte("x"))...)
		},
		"a link": func(t *testing.T, root string) []byte {
			t.Helper()

			return append(
				output(t, root),
				part(resultLink, part(outputPath, []byte(stdOutput+"l")))...)
		},
	}
}

// Digests and folders that do not hold what they say.
func unexpectedBlobs() map[string]func(t *testing.T, root string) []byte {
	return map[string]func(t *testing.T, root string) []byte{
		"a missing blob of size 0": func(t *testing.T, _ string) []byte {
			t.Helper()

			return part(resultFile, append(
				part(outputPath, []byte(stdOutput+"gone")),
				part(fileDigest, digestOf("never stored", 0))...))
		},
		"a wrong blob size": func(t *testing.T, root string) []byte {
			t.Helper()
			blob(t, root, "interface")

			return part(resultFile, append(
				part(outputPath, []byte(stdOutput+"std.rti")),
				part(fileDigest, digestOf("interface", 99999))...))
		},
		"an output path that climbs out": func(t *testing.T, root string) []byte {
			t.Helper()

			return part(resultFile, append(
				part(outputPath, []byte(stdOutput+"../../../../x")),
				part(fileDigest, blob(t, root, "interface"))...))
		},
		"a folder name that climbs out": func(t *testing.T, root string) []byte {
			t.Helper()

			tree := part(treeRoot, part(directoryFile, named("../a", blob(t, root, "theorem"))))

			return part(resultFolder, append(
				part(outputPath, []byte(stdOutput+"std.rti")),
				part(folderTree, blob(t, root, string(tree)))...))
		},
		"a name twice in a folder": func(t *testing.T, root string) []byte {
			t.Helper()

			file := part(directoryFile, named("a", blob(t, root, "theorem")))
			tree := part(treeRoot, append(file, file...))

			return part(resultFolder, append(
				part(outputPath, []byte(stdOutput+"std.rti")),
				part(folderTree, blob(t, root, string(tree)))...))
		},
	}
}

// Both builds get the same entry, so only the rule under test can refuse it.
func TestStdRefusesWhatItDoesNotExpect(t *testing.T) {
	t.Parallel()

	cases := unexpectedParts()
	maps.Copy(cases, unexpectedBlobs())

	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first, second := cache(t, "1s"), cache(t, "2s")
			for _, root := range []string{first, second} {
				put(t, root, acDir, actionKey("std"), result(t, root))
			}

			_, err := makeStd(t, first, second)
			if !errors.Is(err, ErrStd) {
				t.Fatalf("got %v, want ErrStd", err)
			}
		})
	}
}

func TestStdWantsTwoBuilds(t *testing.T) {
	t.Parallel()

	same := cache(t, "1s")
	copied, unnamed := cache(t, "1s"), cache(t, "1s")

	//nolint:gosec // a file of this test
	id, err := os.ReadFile(filepath.Join(same, invocationFile))
	if err != nil {
		t.Fatal(err)
	}

	builtBy(t, copied, strings.TrimSpace(string(id)))
	builtBy(t, unnamed, "")

	for name, second := range map[string]string{
		"the same folder": same, "a copy": copied, "no id": unnamed,
	} {
		_, err = makeStd(t, same, second)
		if !errors.Is(err, ErrStd) {
			t.Errorf("%s: got %v, want ErrStd", name, err)
		}
	}
}

func TestStdWithNothingSharedRefused(t *testing.T) {
	t.Parallel()

	first, second := cache(t, "1s"), cache(t, "1s")
	for _, root := range []string{first, second} {
		err := os.RemoveAll(filepath.Join(root, acDir))
		if err != nil {
			t.Fatal(err)
		}

		entry(t, root, "own", "bazel-out/k8-fastbuild/bin/demo.rti", "mine", "1s")
	}

	err := run([]string{
		stdFlag, firstArg, first, secondArg, second,
		outArg, filepath.Join(t.TempDir(), "std.tar.zst"), "-actions", "0",
	}, io.Discard)
	if !errors.Is(err, ErrStd) {
		t.Fatalf("got %v, want ErrStd", err)
	}
}
