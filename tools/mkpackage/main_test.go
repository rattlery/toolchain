package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/rattlery/core/archive"
	"github.com/rattlery/core/claims"
	"github.com/rattlery/core/manifest"
)

const (
	topDir      = "rattle-toolchain-test/"
	testVersion = "0.1.0"
	anttBody    = "antt binary"
	rattleBody  = "rattle binary"
)

type member struct {
	name string
	body string
	link string
	mode int64
	kind byte
}

func fileMember(name, body string, mode int64) member {
	return member{name: topDir + name, body: body, link: "", mode: mode, kind: tar.TypeReg}
}

func folderMember(name string) member {
	return member{name: topDir + name, body: "", link: "", mode: 0o755, kind: tar.TypeDir}
}

func linkMember(name, target string) member {
	return member{name: topDir + name, body: "", link: target, mode: 0o777, kind: tar.TypeSymlink}
}

func fakeMembers() []member {
	return []member{
		folderMember(""),
		folderMember("bin/"),
		fileMember("bin/antt", anttBody, 0o755),
		fileMember("bin/rattle", rattleBody, 0o755),
		fileMember("licenses/LICENSE", "licence text", 0o644),
		fileMember("model/real.antt", "model", 0o644),
		linkMember("model/alias.antt", "real.antt"),
	}
}

func tarBytes(t *testing.T, members []member) []byte {
	t.Helper()

	var raw bytes.Buffer

	writer := tar.NewWriter(&raw)

	for _, item := range members {
		head := &tar.Header{ //nolint:exhaustruct_v5 // the other header fields are optional
			Typeflag: item.kind,
			Name:     item.name,
			Linkname: item.link,
			Mode:     item.mode,
			Size:     int64(len(item.body)),
		}

		err := writer.WriteHeader(head)
		if err != nil {
			t.Fatal(err)
		}

		_, err = writer.Write([]byte(item.body))
		if err != nil {
			t.Fatal(err)
		}
	}

	err := writer.Close()
	if err != nil {
		t.Fatal(err)
	}

	return raw.Bytes()
}

func bundleBytes(t *testing.T, members []member) []byte {
	t.Helper()

	var packed bytes.Buffer

	enc, err := zstd.NewWriter(&packed)
	if err != nil {
		t.Fatal(err)
	}

	_, err = enc.Write(tarBytes(t, members))
	if err != nil {
		t.Fatal(err)
	}

	err = enc.Close()
	if err != nil {
		t.Fatal(err)
	}

	return packed.Bytes()
}

func sha(text string) string { return manifest.Hash([]byte(text)) }

func newRelease(bundle []byte) *release {
	sum := sha256.Sum256(bundle)

	return &release{
		Version:         testVersion,
		Commit:          "3237c1496bb7566637d2bacf51c67d8c984d4e56",
		Tree:            "9493ee9075eac51400db09d3dbdb5c37357a0a0f",
		Source:          "https://example.com/rattle",
		Bundle:          "bundle.tar.zst",
		BundleSHA256:    manifest.FormatHash(sum),
		AnttSHA256:      sha(anttBody),
		RattleSHA256:    sha(rattleBody),
		SourceDateEpoch: 1797533965,
		SourceSHA256:    "",
		Std:             nil,
	}
}

func writeVersions(t *testing.T, dir string, rel *release) string {
	t.Helper()

	data, err := json.Marshal(versionsFile{Versions: []release{*rel}})
	if err != nil {
		t.Fatal(err)
	}

	name := filepath.Join(dir, "versions.json")

	err = os.WriteFile(name, data, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return name
}

type fixture struct {
	rel      *release
	versions string
	bundle   string
}

func fixtureFor(t *testing.T, members []member) fixture {
	t.Helper()

	dir := t.TempDir()
	data := bundleBytes(t, members)
	rel := newRelease(data)
	bundle := filepath.Join(dir, rel.Bundle)

	err := os.WriteFile(bundle, data, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return fixture{rel: rel, versions: writeVersions(t, dir, rel), bundle: bundle}
}

type built struct {
	hash   string
	packed []byte
	claims []byte
}

func runBuild(t *testing.T, versions, bundle string) (built, error) {
	t.Helper()

	out := filepath.Join(t.TempDir(), "package.tar.gz")
	args := []string{"-versions", versions, "-version", testVersion, "-bundle", bundle, outArg, out}

	var stdout bytes.Buffer

	err := run(args, &stdout)
	if err != nil {
		return built{hash: "", packed: nil, claims: nil}, err
	}

	packed, readErr := os.ReadFile(out) //nolint:gosec // a file of this test
	if readErr != nil {
		t.Fatal(readErr)
	}

	claimed, readErr := os.ReadFile(filepath.Join(filepath.Dir(out), claimsFile))
	if readErr != nil {
		t.Fatal(readErr)
	}

	hash := string(bytes.TrimSpace(stdout.Bytes()))

	return built{hash: hash, packed: packed, claims: claimed}, nil
}

func gunzip(t *testing.T, packed []byte) []byte {
	t.Helper()

	unzip, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}

	raw, err := io.ReadAll(unzip)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func unpackFiles(t *testing.T, packed []byte) map[string]string {
	t.Helper()

	raw := gunzip(t, packed)

	_, _, err := archive.Validate(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("archive refused: %v", err)
	}

	files := map[string]string{}
	reader := tar.NewReader(bytes.NewReader(raw))

	for {
		head, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}

		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}

		files[head.Name] = string(body)
	}
}

func checkClaims(t *testing.T, first, second []byte, antt string) {
	t.Helper()

	if !bytes.Equal(first, second) {
		t.Fatalf("claims differ: %s and %s", first, second)
	}

	var got claims.Claims

	err := json.Unmarshal(first, &got)
	if err != nil {
		t.Fatal(err)
	}

	if got.CompilerHash != antt || len(got.Properties) != 0 {
		t.Fatalf("unexpected claims: %s", first)
	}
}

func TestSameBundleSameArchive(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	first, err := runBuild(t, fix.versions, fix.bundle)
	if err != nil {
		t.Fatal(err)
	}

	second, err := runBuild(t, fix.versions, fix.bundle)
	if err != nil {
		t.Fatal(err)
	}

	if first.hash != second.hash || !bytes.Equal(first.packed, second.packed) {
		t.Fatalf("archives differ: %s and %s", first.hash, second.hash)
	}

	checkClaims(t, first.claims, second.claims, fix.rel.AnttSHA256)

	if logged := manifest.Hash(gunzip(t, first.packed)); first.hash != logged {
		t.Fatalf("printed %s, the log would hold %s", first.hash, logged)
	}

	files := unpackFiles(t, first.packed)

	if files["model/alias.antt"] != "model" || files["bin/antt"] != anttBody {
		t.Fatalf("unexpected files: %v", files)
	}
}

func TestPackageHoldsAReadme(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	got, err := runBuild(t, fix.versions, fix.bundle)
	if err != nil {
		t.Fatal(err)
	}

	text := unpackFiles(t, got.packed)["README.md"]
	if !strings.HasPrefix(text, "# Rattle toolchain\n") || strings.Contains(text, "\r") {
		t.Fatalf("README.md: %q", text)
	}
}

func TestWrongBundleRefused(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	fix.rel.BundleSHA256 = sha("another bundle")

	_, err := runBuild(t, writeVersions(t, filepath.Dir(fix.versions), fix.rel), fix.bundle)
	if !errors.Is(err, ErrBundleHash) {
		t.Fatalf("got %v, want ErrBundleHash", err)
	}
}

func TestWrongBinaryRefused(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	fix.rel.RattleSHA256 = sha("another rattle")

	_, err := runBuild(t, writeVersions(t, filepath.Dir(fix.versions), fix.rel), fix.bundle)
	if !errors.Is(err, ErrBundleHash) {
		t.Fatalf("got %v, want ErrBundleHash", err)
	}
}

func TestUnknownVersionRefused(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())
	out := filepath.Join(t.TempDir(), "package.tar.gz")
	args := []string{
		"-versions",
		fix.versions,
		"-version",
		"9.9.9",
		"-bundle",
		fix.bundle,
		"-out",
		out,
	}

	err := run(args, io.Discard)
	if !errors.Is(err, ErrNoVersion) {
		t.Fatalf("got %v, want ErrNoVersion", err)
	}
}

func TestEscapingLinkRefused(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, append(fakeMembers(), linkMember("model/out.antt", "../../etc/passwd")))

	_, err := runBuild(t, fix.versions, fix.bundle)
	if !errors.Is(err, ErrBundle) {
		t.Fatalf("got %v, want ErrBundle", err)
	}
}

const (
	lockedFile  = "x86/antt/X86/Init.antt"
	backendFile = "x86-user/antt/X86User/Lib.antt"
)

func sourceBytes(t *testing.T) []byte {
	t.Helper()

	var packed bytes.Buffer

	zip := gzip.NewWriter(&packed)

	_, err := zip.Write(tarBytes(t, []member{
		folderMember(""),
		fileMember("rattle/logic/linux/table/model.lock", "0f  "+lockedFile+"\n", 0o644),
		fileMember(
			"rattle/compiler/backend/refinement/model/source/model.lock",
			"0f  "+backendFile+"\n",
			0o644,
		),
		fileMember("rattle/compiler/pool/src/lib.rt", "pool", 0o644),
		fileMember("rattle/compiler/pool/tests/t.rt", "test", 0o644),
		fileMember("rattle/compiler/syntax/src/lib.rt", "internal", 0o644),
		fileMember("rattle/tests/defs.bzl", "rules", 0o644),
		fileMember("rattle/tests/program/main.rt", "test", 0o644),
		fileMember("x86-model/"+backendFile, "backend", 0o644),
		fileMember("rattle/examples/zlib/inflate/BUILD.bazel", "example", 0o644),
		linkMember(
			"rattle/examples/zlib/inflate/src/tables.rt",
			"../../../../third_party/fdeflate/tables.rt",
		),
		fileMember("rattle/third_party/fdeflate/tables.rt", "linked", 0o644),
		fileMember("rattle/examples/zlib/tests/t.rt", "test", 0o644),
		fileMember("rattle/third_party/lean-zip/lean_inflate/BUILD.bazel", "needed", 0o644),
		linkMember("rattle/library/std/src/lib.rt", "../../../third_party/lib.rt"),
		fileMember("rattle/library/std/tests/t.rt", "test", 0o644),
		fileMember("rattle/third_party/lib.rt", "adapted", 0o644),
		fileMember("antt/crates/antt-refiner/src/lib.rs", "//! doc\nmod con;\n", 0o644),
		fileMember("antt/crates/antt-refiner/src/con.rs", "constructors", 0o644),
		fileMember("antt/crates/antt-refiner/src/drive/tests.rs", "test", 0o644),
		fileMember("antt/crates/antt-refiner/src/tests/a.rs", "test", 0o644),
		fileMember("x86-model/"+lockedFile, "locked", 0o644),
		fileMember("x86-model/x86/antt/Unused.antt", "unused", 0o644),
	}))
	if err != nil {
		t.Fatal(err)
	}

	err = zip.Close()
	if err != nil {
		t.Fatal(err)
	}

	return packed.Bytes()
}

type sourced struct {
	fixture

	source string
}

func withSource(t *testing.T) sourced {
	t.Helper()

	fix := fixtureFor(t, fakeMembers())
	source := filepath.Join(t.TempDir(), "source.tar.gz")

	err := os.WriteFile(source, sourceBytes(t), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	files, err := selectSource(source)
	if err != nil {
		t.Fatal(err)
	}

	fix.rel.SourceSHA256, err = treeHash(files)
	if err != nil {
		t.Fatal(err)
	}

	return sourced{fixture: fix, source: source}
}

func TestSourceAddsWorkspace(t *testing.T) {
	t.Parallel()

	fix := withSource(t)

	packed, err := build(fix.rel, fix.bundle, fix.source)
	if err != nil {
		t.Fatal(err)
	}

	files := unpackFiles(t, packed.data)
	refiner := "src/rattle/antt/crates/antt-refiner/src/"

	for name, want := range map[string]string{
		"src/rattle/library/std/src/lib.rt": "adapted", "src/x86-model/" + lockedFile: "locked",
		refiner + "constructors.rs":           "constructors",
		refiner + "lib.rs":                    "//! doc\n" + renamed,
		"src/x86-model/" + backendFile:        "backend",
		"src/rattle/compiler/pool/src/lib.rt": "pool", "src/rattle/tests/defs.bzl": "rules",
		"src/rattle/examples/zlib/inflate/BUILD.bazel":             "example",
		"src/rattle/examples/zlib/inflate/src/tables.rt":           "linked",
		"src/rattle/third_party/lean-zip/lean_inflate/BUILD.bazel": "needed",
	} {
		if files[name] != want {
			t.Errorf("%s is %q, want %q", name, files[name], want)
		}
	}

	for _, name := range []string{
		"src/rattle/library/std/tests/t.rt", "src/x86-model/x86/antt/Unused.antt", refiner + "con.rs",
		"src/rattle/build/rattle", refiner + "drive/tests.rs", refiner + "tests/a.rs",
		"src/rattle/compiler/pool/tests/t.rt", "src/rattle/compiler/syntax/src/lib.rt",
		"src/rattle/tests/program/main.rt",
		"src/rattle/examples/zlib/tests/t.rt", "src/rattle/third_party/fdeflate/tables.rt",
	} {
		if _, found := files[name]; found {
			t.Errorf("%s should be left out", name)
		}
	}
}

func TestWrongSourceRefused(t *testing.T) {
	t.Parallel()

	fix := withSource(t)
	fix.rel.SourceSHA256 = sha("another source")

	_, err := build(fix.rel, fix.bundle, fix.source)
	if !errors.Is(err, ErrSourceHash) {
		t.Fatalf("got %v, want ErrSourceHash", err)
	}
}

func TestManifestAccepted(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	got, err := runBuild(t, fix.versions, fix.bundle)
	if err != nil {
		t.Fatal(err)
	}

	files := unpackFiles(t, got.packed)

	man, code := manifest.Parse([]byte(files[archive.ManifestName]))
	if code != "" {
		t.Fatalf("manifest refused: %s", code)
	}

	if man.Name != packageName || man.Version != testVersion ||
		man.Toolchain != fix.rel.AnttSHA256 {
		t.Fatalf("unexpected manifest: %+v", man)
	}

	source, err := archive.SourceHash(gunzip(t, got.packed))
	if err != nil {
		t.Fatal(err)
	}

	if len(man.Files) != 1 || man.Files[0].Hash != source.Hash || man.Files[0].Size != source.Size {
		t.Fatalf("source file %+v does not match %+v", man.Files, source)
	}
}

func TestToolchainJSON(t *testing.T) {
	t.Parallel()

	fix := fixtureFor(t, fakeMembers())

	got, err := runBuild(t, fix.versions, fix.bundle)
	if err != nil {
		t.Fatal(err)
	}

	var info toolchainInfo

	err = json.Unmarshal([]byte(unpackFiles(t, got.packed)[toolchainFile]), &info)
	if err != nil {
		t.Fatal(err)
	}

	if info.Commit != fix.rel.Commit || info.Antt != fix.rel.AnttSHA256 ||
		info.Rattle != fix.rel.RattleSHA256 {
		t.Fatalf("unexpected toolchain.json: %+v", info)
	}
}

func TestVersionsFileIsComplete(t *testing.T) {
	t.Parallel()

	rel, err := loadRelease(filepath.Join("..", "..", ".config", "versions.json"), testVersion)
	if err != nil {
		t.Fatal(err)
	}

	for _, hash := range []string{rel.BundleSHA256, rel.AnttSHA256, rel.RattleSHA256} {
		_, err = manifest.ParseHash(hash)
		if err != nil {
			t.Fatalf("bad hash %q: %v", hash, err)
		}
	}

	if len(rel.Commit) != 40 || len(rel.Tree) != 40 || rel.Bundle == "" {
		t.Fatalf("bad entry: %+v", rel)
	}
}
