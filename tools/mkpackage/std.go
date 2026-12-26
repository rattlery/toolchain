package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// 49 actions of the standard library, 6 of the logic and 1 that copies rattle.
const sharedActions = 56

const (
	acDir   = "ac"
	casDir  = "cas"
	fanOut  = 2
	stdFlag = "std"
)

var (
	ErrStd = errors.New("standard library cache is not usable")

	entryName    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sharedOutput = regexp.MustCompile(`^bazel-out/[^/]+/bin/external/rattle\+/`)
)

type stdInfo struct {
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
	UnpackedSize int64  `json:"unpackedSize"`
}

type action struct {
	outputs map[string]string
	blobs   []digest
	trees   []digest
}

func runStd(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("mkpackage std", flag.ContinueOnError)
	first := flags.String("first", "", "disk cache of the first build")
	second := flags.String("second", "", "disk cache of the second, separate build")
	out := flags.String("out", "", "std.tar.zst to write")
	actions := flags.Int("actions", sharedActions, "shared actions the file must hold")

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("flags: %w", err)
	}

	if *first == "" || *second == "" || *out == "" {
		return fmt.Errorf("%w: -first, -second and -out are required", ErrStd)
	}

	shared, err := compareBuilds(*first, *second)
	if err != nil {
		return err
	}

	if shared.actions != *actions {
		return fmt.Errorf("%w: %d shared actions, want %d", ErrStd, shared.actions, *actions)
	}

	info, err := writeStd(*first, shared.files, *out)
	if err != nil {
		return err
	}

	err = json.NewEncoder(stdout).Encode(info)
	if err != nil {
		return fmt.Errorf("print std: %w", err)
	}

	return nil
}

type comparison struct {
	files   []string
	actions int
}

func compareBuilds(first, second string) (*comparison, error) {
	one, err := sharedEntries(first)
	if err != nil {
		return nil, err
	}

	two, err := sharedEntries(second)
	if err != nil {
		return nil, err
	}

	keys := slices.Sorted(maps.Keys(one))
	if other := slices.Sorted(maps.Keys(two)); !slices.Equal(keys, other) {
		return nil, fmt.Errorf(
			"%w: the builds have different action keys, %d and %d of them",
			ErrStd, len(keys), len(other),
		)
	}

	files := map[string]bool{}

	for _, key := range keys {
		if !maps.Equal(one[key].outputs, two[key].outputs) {
			return nil, fmt.Errorf("%w: action %s has different output digests", ErrStd, key)
		}

		files[entryPath(acDir, key)] = true

		err = addBlobs(first, one[key], files)
		if err != nil {
			return nil, fmt.Errorf("action %s: %w", key, err)
		}
	}

	return &comparison{files: slices.Sorted(maps.Keys(files)), actions: len(keys)}, nil
}

func entryPath(kind, key string) string { return path.Join(kind, key[:fanOut], key) }

func sharedEntries(root string) (map[string]*action, error) {
	found := map[string]*action{}

	err := fs.WalkDir(os.DirFS(root), acDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		key := path.Base(name)
		if !entryName.MatchString(key) || name != entryPath(acDir, key) {
			return fmt.Errorf("%w: unexpected file %s", ErrStd, name)
		}

		got, shared, err := readAction(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("action %s: %w", key, err)
		}

		if shared {
			found[key] = got
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", root, err)
	}

	return found, nil
}

// readAction tells whether the entry is one of the shared ones: every output is the toolchain's.
func readAction(name string) (*action, bool, error) {
	data, err := os.ReadFile(name) //nolint:gosec // inside a folder the operator names
	if err != nil {
		return nil, false, fmt.Errorf("read entry: %w", err)
	}

	got, err := parseAction(data)
	if err != nil {
		return nil, false, err
	}

	shared, other := 0, 0

	for output := range got.outputs {
		switch {
		case output == exitKey:
		case sharedOutput.MatchString(output):
			shared++
		default:
			other++
		}
	}

	if shared > 0 && other > 0 {
		return nil, false, fmt.Errorf("%w: outputs both inside and outside the toolchain", ErrStd)
	}

	return got, shared > 0, nil
}

func addBlobs(root string, got *action, files map[string]bool) error {
	blobs := got.blobs

	for _, tree := range got.trees {
		//nolint:gosec // inside a folder the operator names
		data, err := os.ReadFile(filepath.Join(root, entryPath(casDir, tree.hash)))
		if err != nil {
			return fmt.Errorf("%w: output folder: %w", ErrStd, err)
		}

		inside, err := treeFiles(data)
		if err != nil {
			return err
		}

		blobs = append(append(blobs, tree), inside...)
	}

	for _, blob := range blobs {
		if !entryName.MatchString(blob.hash) {
			return fmt.Errorf("%w: digest %q", ErrStd, blob.hash)
		}

		name := entryPath(casDir, blob.hash)

		_, err := os.Stat(filepath.Join(root, name))
		// Bazel never stores or asks for the empty blob.
		if errors.Is(err, fs.ErrNotExist) && blob.size == 0 {
			continue
		}

		if err != nil {
			return fmt.Errorf("%w: %w", ErrStd, err)
		}

		files[name] = true
	}

	return nil
}

func writeStd(root string, files []string, out string) (*stdInfo, error) {
	temp, err := os.CreateTemp(filepath.Dir(out), ".std-*")
	if err != nil {
		return nil, fmt.Errorf("write std: %w", err)
	}

	defer os.Remove(temp.Name()) //nolint:errcheck // gone already once renamed

	unpacked, err := packStd(root, files, temp)

	err = errors.Join(err, temp.Close())
	if err != nil {
		return nil, err
	}

	info, err := hashSized(temp.Name())
	if err != nil {
		return nil, err
	}

	err = os.Rename(temp.Name(), out)
	if err != nil {
		return nil, fmt.Errorf("write std: %w", err)
	}

	info.UnpackedSize = unpacked

	return info, nil
}

func packStd(root string, files []string, out io.Writer) (int64, error) {
	// One goroutine, so that the same input gives the same bytes.
	zip, err := zstd.NewWriter(out, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return 0, fmt.Errorf("compress std: %w", err)
	}

	writer := tar.NewWriter(zip)
	total := int64(0)

	for _, name := range files {
		size, addErr := addFile(writer, root, name)
		if addErr != nil {
			return 0, errors.Join(addErr, zip.Close())
		}

		total += size
	}

	err = errors.Join(writer.Close(), zip.Close())
	if err != nil {
		return 0, fmt.Errorf("compress std: %w", err)
	}

	return total, nil
}

func addFile(writer *tar.Writer, root, name string) (int64, error) {
	file, err := os.Open(filepath.Join(root, name)) //nolint:gosec // a checked digest name
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	defer file.Close() //nolint:errcheck // only read

	stat, err := file.Stat()
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	err = writer.WriteHeader(&tar.Header{ //nolint:exhaustruct_v5 // the rest stays zero
		Typeflag: tar.TypeReg, Name: name, Size: stat.Size(), Mode: fileMode,
		ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR,
	})
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	sum := sha256.New()

	_, err = io.Copy(io.MultiWriter(writer, sum), file)
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	if strings.HasPrefix(name, casDir+"/") && hex.EncodeToString(sum.Sum(nil)) != path.Base(name) {
		return 0, fmt.Errorf("%w: %s does not match its name", ErrStd, name)
	}

	return stat.Size(), nil
}

func hashSized(name string) (*stdInfo, error) {
	stat, err := os.Stat(name)
	if err != nil {
		return nil, fmt.Errorf("size of %s: %w", name, err)
	}

	sum, err := hashFile(name)
	if err != nil {
		return nil, err
	}

	return &stdInfo{SHA256: sum, Size: stat.Size(), UnpackedSize: 0}, nil
}

func checkStd(pinned *stdInfo, name string) error {
	if name == "" {
		return nil
	}

	if pinned == nil {
		return fmt.Errorf("%w: versions.json pins no %s for this version", ErrStd, stdFlag)
	}

	got, err := hashSized(name)
	if err != nil {
		return err
	}

	if got.SHA256 != pinned.SHA256 || got.Size != pinned.Size {
		return fmt.Errorf(
			"%w: the file is %s, versions.json says %s",
			ErrStd, got.SHA256, pinned.SHA256,
		)
	}

	return nil
}
