package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/rattlery/core/archive"
	"github.com/rattlery/core/manifest"
)

const (
	workspace = "src/rattle/"
	refiner   = workspace + "antt/crates/antt-refiner/src/"
	renamed   = "// Modified by Rattlery: con.rs is constructors.rs, since Windows reserves the name.\n" +
		"#[path = \"constructors.rs\"]\nmod con;\n"
	modelLock = "rattle/logic/linux/table/model.lock"
)

var ErrSource = errors.New("source is not usable")

func addSource(tree fstest.MapFS, rel *release, source string) error {
	files, err := selectSource(source)
	if err != nil {
		return err
	}

	got, err := treeHash(files)
	if err != nil {
		return err
	}

	if got != rel.SourceSHA256 {
		return fmt.Errorf(
			"%w: source is %s, versions.json says %s",
			ErrSourceHash,
			got,
			rel.SourceSHA256,
		)
	}

	maps.Copy(tree, files)

	return nil
}

func treeHash(files fstest.MapFS) (string, error) {
	digest := sha256.New()

	err := archive.Write(digest, files)
	if err != nil {
		return "", fmt.Errorf("hash source: %w", err)
	}

	return manifest.FormatHash([sha256.Size]byte(digest.Sum(nil))), nil
}

func selectSource(source string) (fstest.MapFS, error) {
	file, err := os.Open(source) //nolint:gosec // a path the operator names
	if err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}

	files, err := readSource(file)

	return files, errors.Join(err, file.Close())
}

func readSource(in io.Reader) (fstest.MapFS, error) {
	unzip, err := gzip.NewReader(in)
	if err != nil {
		return nil, fmt.Errorf("decompress source: %w", err)
	}

	all, err := readTar(io.LimitReader(unzip, maxUnpacked))
	if err != nil {
		return nil, err
	}

	locked, err := lockedModel(all)
	if err != nil {
		return nil, err
	}

	links := slices.DeleteFunc(all.links, func(item link) bool {
		_, taken := destination(item.from, locked)

		return !taken
	})

	err = resolve(all.tree, links)
	if err != nil {
		return nil, err
	}

	for name := range locked {
		if _, found := all.tree[name]; !found {
			return nil, fmt.Errorf("%w: %s is missing", ErrSource, name)
		}
	}

	files := fstest.MapFS{}

	for name, file := range all.tree {
		to, taken := destination(name, locked)
		if taken && !file.Mode.IsDir() {
			files[to] = file
		}
	}

	return files, renameReserved(files)
}

func renameReserved(files fstest.MapFS) error {
	file, found := files[refiner+"con.rs"]
	if !found {
		return nil
	}

	root, found := files[refiner+"lib.rs"]
	if !found || !bytes.Contains(root.Data, []byte("\nmod con;\n")) {
		return fmt.Errorf("%w: %slib.rs does not declare mod con", ErrSource, refiner)
	}

	data := bytes.Replace(root.Data, []byte("\nmod con;\n"), []byte("\n"+renamed), 1)
	files[refiner+"lib.rs"] = mapFile(data, root.Mode)
	files[refiner+"constructors.rs"] = file
	delete(files, refiner+"con.rs")

	return nil
}

func lockedModel(all *unpacked) (map[string]bool, error) {
	lock, found := all.tree[modelLock]
	if !found {
		return nil, fmt.Errorf("%w: %s is missing", ErrSource, modelLock)
	}

	locked := map[string]bool{}

	for line := range strings.Lines(string(lock.Data)) {
		_, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok {
			return nil, fmt.Errorf("%w: bad line in %s", ErrSource, modelLock)
		}

		locked["x86-model/"+name] = true
	}

	return locked, nil
}

func destination(name string, locked map[string]bool) (string, bool) {
	top, rest, _ := strings.Cut(name, "/")

	switch top {
	case "x86-model":
		return "src/" + name, locked[name] || isNotice(name)
	case "rattle":
		return "src/" + name, takenFromRattle(rest)
	case "antt":
		return workspace + name, takenFromAntt(rest)
	default:
		return "", false
	}
}

func takenFromRattle(name string) bool {
	part, _, _ := strings.Cut(name, "/")

	switch part {
	case "bazel", "library", "logic":
		return !unused(name)
	case "third_party":
		return isNotice(name)
	}

	roots := []string{
		"MODULE.bazel",
		"BUILD.bazel",
		"REPO.bazel",
		".bazelrc",
		".bazelversion",
		"LICENSE",
		"NOTICE",
		"antt/BUILD.bazel",
	}

	return slices.Contains(roots, name)
}

func takenFromAntt(name string) bool {
	part, _, _ := strings.Cut(name, "/")

	switch part {
	case "crates":
		return !unused(name) && !testModule(name)
	case "kernels", "lib":
		return !unused(name)
	case "port":
		used := strings.HasPrefix(name, "port/collections/") ||
			strings.HasPrefix(name, "port/seplogic/")

		return used && !unused(name)
	case "third_party":
		return isNotice(name)
	}

	return slices.Contains([]string{"Cargo.lock", "Cargo.toml", "LICENSE", "NOTICE.md"}, name)
}

func unused(name string) bool {
	for segment := range strings.SplitSeq(path.Dir(name), "/") {
		switch segment {
		case "src":
			return false
		case "tests", "benches", "bench", "examples", "fixtures", "docs":
			return true
		}
	}

	return false
}

func testModule(name string) bool {
	_, inSource, found := strings.Cut(name, "/src/")

	return found && (path.Base(inSource) == "tests.rs" ||
		slices.Contains(strings.Split(path.Dir(inSource), "/"), "tests"))
}

func isNotice(name string) bool {
	base := path.Base(name)

	return strings.HasPrefix(base, "LICENSE") || strings.HasPrefix(base, "NOTICE") ||
		strings.HasPrefix(base, "COPYING")
}
