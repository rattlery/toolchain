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
	"google.golang.org/protobuf/encoding/protowire"
)

// 49 actions of the standard library, 6 of the logic and 1 that copies rattle.
const sharedActions = 56

// tools/stdcache writes it after each build, with the id Bazel ran under.
const invocationFile = "invocation_id"

// Bazel never stores or asks for the empty blob.
const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	acDir   = "ac"
	casDir  = "cas"
	fanOut  = 2
	stdFlag = "std"
)

var (
	ErrStd = errors.New("standard library cache is not usable")

	entryName    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	invocationID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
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

	shared, err := compareBuilds(*first, *second, stdout)
	if err != nil {
		return err
	}

	if shared.actions == 0 || shared.actions != *actions {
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

func twoBuilds(first, second string, stdout io.Writer) error {
	var ids [2]string

	for idx, root := range []string{first, second} {
		//nolint:gosec // inside a folder the operator names
		data, err := os.ReadFile(filepath.Join(root, invocationFile))
		if err != nil {
			return fmt.Errorf("%w: which build made %s: %w", ErrStd, root, err)
		}

		ids[idx] = strings.TrimSpace(string(data))
		if !invocationID.MatchString(ids[idx]) {
			return fmt.Errorf("%w: %s holds no invocation id", ErrStd, root)
		}
	}

	if ids[0] == ids[1] {
		return fmt.Errorf("%w: both caches come from build %s", ErrStd, ids[0])
	}

	_, err := fmt.Fprintf(stdout, "builds %s and %s\n", ids[0], ids[1])
	if err != nil {
		return fmt.Errorf("print builds: %w", err)
	}

	return nil
}

type comparison struct {
	files   []string
	actions int
}

func compareBuilds(first, second string, stdout io.Writer) (*comparison, error) {
	err := twoBuilds(first, second, stdout)
	if err != nil {
		return nil, err
	}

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

// readAction tells whether the entry is one of the shared ones: it has an output of the toolchain.
func readAction(name string) (*action, bool, error) {
	data, err := os.ReadFile(name) //nolint:gosec // inside a folder the operator names
	if err != nil {
		return nil, false, fmt.Errorf("read entry: %w", err)
	}

	paths, err := outputPaths(data)
	if err != nil || !slices.ContainsFunc(paths, sharedOutput.MatchString) {
		return nil, false, err
	}

	got, err := parseAction(data)
	if err != nil {
		return nil, false, err
	}

	return got, true, nil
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
		if blob.hash == emptyHash && blob.size == 0 {
			continue
		}

		name := entryPath(casDir, blob.hash)

		stat, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			return fmt.Errorf("%w: %w", ErrStd, err)
		}

		//nolint:gosec // a file's size is never negative
		if uint64(stat.Size()) != blob.size {
			return fmt.Errorf("%w: %s is not %d bytes", ErrStd, name, blob.size)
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
	data, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // a checked digest name
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	if strings.HasPrefix(name, acDir+"/") {
		data, err = dropMetadata(data)
		if err != nil {
			return 0, fmt.Errorf("pack %s: %w", name, err)
		}
	} else if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != path.Base(name) {
		return 0, fmt.Errorf("%w: %s does not match its name", ErrStd, name)
	}

	err = writer.WriteHeader(&tar.Header{ //nolint:exhaustruct_v5 // the rest stays zero
		Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: fileMode,
		ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR,
	})
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	_, err = writer.Write(data)
	if err != nil {
		return 0, fmt.Errorf("pack %s: %w", name, err)
	}

	return int64(len(data)), nil
}

// Bazel puts where and when an action ran into its metadata, which no second build repeats.
func dropMetadata(data []byte) ([]byte, error) {
	kept := make([]byte, 0, len(data))

	for len(data) > 0 {
		number, _, size := protowire.ConsumeField(data)
		if size < 0 {
			return nil, fmt.Errorf("%w: a broken entry", ErrStd)
		}

		if number != resultMetadata {
			kept = append(kept, data[:size]...)
		}

		data = data[size:]
	}

	return kept, nil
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

func checkStd(rel *release, name string) error {
	pinned := rel.Std
	if name == "" && pinned != nil {
		return fmt.Errorf("%w: versions.json pins a file: name it with -%s", ErrStd, stdFlag)
	}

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

	return checkInside(rel, name)
}

// checkInside wants the version's compiler in the file and the pinned unpacked size.
func checkInside(rel *release, name string) error {
	compiler := strings.TrimPrefix(rel.RattleSHA256, "sha256:")
	if !entryName.MatchString(compiler) {
		return fmt.Errorf("%w: rattleSha256 is %q", ErrStd, rel.RattleSHA256)
	}

	file, err := os.Open(name) //nolint:gosec // a path the operator names
	if err != nil {
		return fmt.Errorf("open std: %w", err)
	}

	defer file.Close() //nolint:errcheck // only read

	unzip, err := zstd.NewReader(file)
	if err != nil {
		return fmt.Errorf("read std: %w", err)
	}

	defer unzip.Close()

	reader := tar.NewReader(unzip)
	total, found := int64(0), false

	for {
		head, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}

		if nextErr != nil {
			return fmt.Errorf("read std: %w", nextErr)
		}

		total += head.Size
		found = found || head.Name == entryPath(casDir, compiler)
	}

	if !found {
		return fmt.Errorf("%w: the file was not built with rattle %s", ErrStd, compiler)
	}

	if total != rel.Std.UnpackedSize {
		return fmt.Errorf(
			"%w: it unpacks to %d bytes, versions.json says %d",
			ErrStd, total, rel.Std.UnpackedSize,
		)
	}

	return nil
}
