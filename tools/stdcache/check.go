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
	"time"

	"github.com/klauspost/compress/zstd"
)

var (
	member       = regexp.MustCompile(`^(ac|cas)/[0-9a-f]{2}/[0-9a-f]{64}$`)
	sharedOutput = regexp.MustCompile(`^bazel-out/[^/]+/bin/external/rattle\+/`)
	versionForm  = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
)

const machineFile = "/etc/machine-id"

type actionDigest struct {
	Hash string `json:"hash"`
}

type spawn struct {
	Digest        actionDigest `json:"digest"`
	TargetLabel   string       `json:"targetLabel"`
	Runner        string       `json:"runner"`
	ListedOutputs []string     `json:"listedOutputs"`
	CacheHit      bool         `json:"cacheHit"`
}

type host struct {
	Machine string `json:"machine"`
	CPU     string `json:"cpu"`
}

type result struct {
	Builder   host   `json:"builder"`
	Checker   host   `json:"checker"`
	SHA256    string `json:"sha256"`
	Date      string `json:"date"`
	CacheHits int    `json:"cacheHits"`
}

func checkStd(ctx context.Context, opts *options, stdout io.Writer) error {
	want, err := readRecord(opts.record)
	if err != nil {
		return err
	}

	checker, err := otherMachine(want, machineFile)
	if err != nil {
		return err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("home folder: %w", err)
	}

	err = clean(opts.work)
	if err != nil {
		return err
	}

	err = preflight(ctx, want.Bazel, checkNeeds, filepath.Dir(opts.work), home)
	if err != nil {
		return err
	}

	// The package build's own checks, on the file that will be published.
	err = command(ctx, "", nil, "go", "run", "./tools/mkpackage", "std",
		"-verify", opts.std, "-record", opts.record)
	if err != nil {
		return err
	}

	// Where the client puts it.
	cache := filepath.Join(home, ".cache", "rtly", "std", want.Version)

	keys, err := unpackFresh(opts, cache)
	if err != nil {
		return err
	}

	spawns, err := rebuild(ctx, opts, want, cache)
	if err != nil {
		return err
	}

	err = errors.Join(allHits(spawns, keys), spawns.Close())
	if err != nil {
		return err
	}

	return report(filepath.Join(opts.work, checkFile), &result{
		Builder: host{Machine: want.Machine, CPU: want.CPU}, Checker: *checker,
		SHA256: want.Std.SHA256, Date: time.Now().UTC().Format(time.RFC3339),
		CacheHits: len(keys),
	}, stdout)
}

// otherMachine gives this machine, which must not be the one that built the file.
func otherMachine(want *record, idFile string) (*host, error) {
	if want.Machine == "" || want.CPU == "" || want.User == "" ||
		!versionForm.MatchString(want.Version) {
		return nil, fmt.Errorf("%w: the record lacks its machine, CPU, user or version", ErrStd)
	}

	machine, err := machineID(idFile)
	if err != nil {
		return nil, err
	}

	if machine == want.Machine {
		return nil, fmt.Errorf("%w: this is the machine that built the file", ErrStd)
	}

	user, err := currentUser()
	if err != nil {
		return nil, err
	}

	if user == want.User {
		return nil, fmt.Errorf("%w: run the check as another user than %s", ErrStd, user)
	}

	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return nil, fmt.Errorf("CPU model: %w", err)
	}

	return &host{Machine: machine, CPU: cpuModel(string(info))}, nil
}

// clean removes what an earlier check left, and nothing that check did not make.
func clean(work string) error {
	cache, err := os.ReadFile(filepath.Join(work, markFile)) //nolint:gosec // the operator's folder
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("clean up: %w", err)
	}

	return errors.Join(remove(string(cache)), remove(work))
}

// remove deletes a tree in which Bazel leaves folders read-only.
func remove(dir string) error {
	//nolint:gosec // a folder check made itself
	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}

		return os.Chmod(name, dirMode) //nolint:gosec // our own folder, being removed
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clean up: %w", err)
	}

	err = os.RemoveAll(dir) //nolint:gosec // a folder check made itself
	if err != nil {
		return fmt.Errorf("clean up: %w", err)
	}

	return nil
}

// unpackFresh marks the work folder before it unpacks, so that the next run can clean up.
func unpackFresh(opts *options, cache string) ([]string, error) {
	_, err := os.Lstat(cache)
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: delete %s, which check did not make", ErrStd, cache)
	}

	err = os.Mkdir(opts.work, dirMode)
	if err != nil {
		return nil, fmt.Errorf("work folder: %w", err)
	}

	err = os.WriteFile(filepath.Join(opts.work, markFile), []byte(cache), fileMode)
	if err != nil {
		return nil, fmt.Errorf("work folder: %w", err)
	}

	err = unpack(opts.std, cache)
	if err != nil {
		return nil, err
	}

	return actionKeys(cache)
}

func actionKeys(cache string) ([]string, error) {
	names, err := fs.Glob(os.DirFS(cache), "ac/*/*")
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}

	keys := make([]string, 0, len(names))
	for _, name := range names {
		keys = append(keys, path.Base(name))
	}

	if len(keys) != sharedActions {
		return nil, fmt.Errorf("%w: the file holds %d entries, want %d",
			ErrStd, len(keys), sharedActions)
	}

	return keys, nil
}

func report(name string, got *result, stdout io.Writer) error {
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		return fmt.Errorf("write result: %w", err)
	}

	err = os.WriteFile(name, append(data, '\n'), fileMode)
	if err != nil {
		return fmt.Errorf("write result: %w", err)
	}

	_, err = fmt.Fprintf(stdout, "all %d standard library actions were disk cache hits: %s\n",
		got.CacheHits, name)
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

// allHits reads Bazel's execution log. The standard library actions the build asked for
// must be the file's entries, each one a hit.
func allHits(log io.Reader, keys []string) error {
	decoder := json.NewDecoder(log)
	ran := 0
	hit := map[string]bool{}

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

		ran++

		if got.CacheHit && got.Runner == "disk cache hit" {
			hit[got.Digest.Hash] = true
		} else {
			missed = append(missed, got.TargetLabel)
		}
	}

	unused := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return hit[key] })
	if ran != len(keys) || len(missed) > 0 || len(unused) > 0 {
		return fmt.Errorf(
			"%w: %d standard library actions ran, the file holds %d, not hit: %q, unused: %q",
			ErrStd, ran, len(keys), missed, unused)
	}

	return nil
}
