package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

var (
	member       = regexp.MustCompile(`^(ac|cas)/[0-9a-f]{2}/[0-9a-f]{64}$`)
	sharedOutput = regexp.MustCompile(`^bazel-out/[^/]+/bin/external/rattle\+/`)
)

type spawn struct {
	TargetLabel   string   `json:"targetLabel"`
	Runner        string   `json:"runner"`
	ListedOutputs []string `json:"listedOutputs"`
	CacheHit      bool     `json:"cacheHit"`
}

func checkStd(ctx context.Context, opts *options, stdout io.Writer) error {
	want, err := readRecord(opts.record)
	if err != nil {
		return err
	}

	checker, err := currentUser()
	if err != nil {
		return err
	}

	if checker == want.User {
		return fmt.Errorf("%w: run the check as another user than %s", ErrStd, checker)
	}

	err = sameFile(opts.std, want.Std)
	if err != nil {
		return err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("home folder: %w", err)
	}

	// Where the client puts it.
	cache := filepath.Join(home, ".cache", "rtly", "std", filepath.Base(want.Version))

	err = unpack(opts.std, cache)
	if err != nil {
		return err
	}

	spawns, err := rebuild(ctx, opts, want, cache)
	if err != nil {
		return err
	}

	err = errors.Join(allHits(spawns, opts.actions), spawns.Close())
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(stdout, "all %d standard library actions were disk cache hits\n",
		opts.actions)
	if err != nil {
		return fmt.Errorf("print result: %w", err)
	}

	return nil
}

// rebuild builds the demo on the unpacked cache, under a PATH the builder did not have.
func rebuild(ctx context.Context, opts *options, want *record, cache string) (*os.File, error) {
	err := prepare(ctx, opts.work, want.Rtly, filepath.Join(opts.work, "other-path"))
	if err != nil {
		return nil, err
	}

	project, err := demo(ctx, filepath.Join(opts.work, "project"), want.Version)
	if err != nil {
		return nil, err
	}

	name := filepath.Join(opts.work, "spawns.json")

	err = bazelTest(ctx, opts, project, filepath.Join(opts.work, "bazel"), cache,
		"--execution_log_json_file="+name)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(name) //nolint:gosec // written by this run
	if err != nil {
		return nil, fmt.Errorf("execution log: %w", err)
	}

	return file, nil
}

func sameFile(name string, want stdInfo) error {
	file, err := os.Open(name) //nolint:gosec // a path the operator names
	if err != nil {
		return fmt.Errorf("open std: %w", err)
	}

	defer file.Close() //nolint:errcheck // only read

	sum := sha256.New()

	size, err := io.Copy(sum, file)
	if err != nil {
		return fmt.Errorf("read std: %w", err)
	}

	got := "sha256:" + hex.EncodeToString(sum.Sum(nil))
	if got != want.SHA256 || size != want.Size {
		return fmt.Errorf("%w: the file is %s, the record says %s", ErrStd, got, want.SHA256)
	}

	return nil
}

// unpack writes the file into a new folder, in Bazel's --disk_cache layout.
func unpack(name, dir string) error {
	_, err := os.Lstat(dir)
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s must not exist yet", ErrStd, dir)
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

	err = os.MkdirAll(dir, dirMode)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}

	defer root.Close() //nolint:errcheck // nothing is written through it after this

	return unpackInto(root, tar.NewReader(unzip))
}

func unpackInto(root *os.Root, reader *tar.Reader) error {
	for {
		head, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read std: %w", err)
		}

		if head.Typeflag != tar.TypeReg || !member.MatchString(head.Name) {
			return fmt.Errorf("%w: unexpected entry %q", ErrStd, head.Name)
		}

		err = writeMember(root, head.Name, reader)
		if err != nil {
			return err
		}
	}
}

func writeMember(root *os.Root, name string, data io.Reader) error {
	err := root.MkdirAll(path.Dir(name), dirMode)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}

	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, sum), data)

	err = errors.Join(err, file.Close())
	if err != nil {
		return fmt.Errorf("unpack %s: %w", name, err)
	}

	if strings.HasPrefix(name, "cas/") && hex.EncodeToString(sum.Sum(nil)) != path.Base(name) {
		return fmt.Errorf("%w: %s does not match its name", ErrStd, name)
	}

	return nil
}

// allHits reads Bazel's execution log and wants every standard library action from the cache.
func allHits(log io.Reader, want int) error {
	decoder := json.NewDecoder(log)
	seen := 0

	var missed []string

	for {
		var got spawn

		err := decoder.Decode(&got)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("execution log: %w", err)
		}

		if !slices.ContainsFunc(got.ListedOutputs, sharedOutput.MatchString) {
			continue
		}

		seen++

		if !got.CacheHit || got.Runner != "disk cache hit" {
			missed = append(missed, got.TargetLabel)
		}
	}

	if seen != want || len(missed) > 0 {
		return fmt.Errorf("%w: %d standard library actions ran, want %d, not from the cache: %q",
			ErrStd, seen, want, missed)
	}

	return nil
}
