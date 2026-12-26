// Command stdcache makes the standard library file on a builder and checks it on another.
//
// Run it from the repository root on x86-64 Linux, with go and bazel on PATH:
//
//	stdcache build -rtly VERSION -version VERSION [-work DIR]
//	stdcache check -std FILE -record FILE [-work DIR]
//
// check writes std-check.json into its work folder, and clears that folder when run again.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	buildMode = "build"
	checkMode = "check"
	stdFile   = "std.tar.zst"
	checkFile = "std-check.json"
	// Marks a work folder of check as its own and names the cache folder it made.
	markFile = ".stdcache-check"
	dirMode  = 0o750
	fileMode = 0o600

	defaultJobs   = 6
	sharedActions = 56
)

var ErrStd = errors.New("stdcache")

type stdInfo struct {
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
	UnpackedSize int64  `json:"unpackedSize"`
}

type record struct {
	Version        string  `json:"version"`
	CompilerSHA256 string  `json:"compilerSha256"`
	Rtly           string  `json:"rtly"`
	Bazel          string  `json:"bazel"`
	CPU            string  `json:"cpu"`
	Machine        string  `json:"machine"`
	User           string  `json:"user"`
	Std            stdInfo `json:"std"`
}

type options struct {
	rtly, version, versions, std, record, work string
	jobs, actions                              int
}

func main() {
	log.SetFlags(0)

	err := run(context.Background(), os.Args[1:], os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != buildMode && args[0] != checkMode {
		return fmt.Errorf("%w: the mode is %s or %s", ErrStd, buildMode, checkMode)
	}

	opts, err := parse(args[0], args[1:])
	if err != nil {
		return err
	}

	if args[0] == buildMode {
		return buildStd(ctx, opts, stdout)
	}

	return checkStd(ctx, opts, stdout)
}

func parse(mode string, args []string) (*options, error) {
	opts := new(options)
	flags := flag.NewFlagSet("stdcache "+mode, flag.ContinueOnError)
	flags.StringVar(&opts.work, "work", "std-work", "new folder for the builds")
	flags.IntVar(&opts.jobs, "jobs", defaultJobs, "Bazel jobs")

	if mode == buildMode {
		flags.IntVar(&opts.actions, "actions", sharedActions, "shared actions the file holds")
		flags.StringVar(&opts.rtly, "rtly", "", "rtly version to build with")
		flags.StringVar(&opts.version, "version", "", "published toolchain version to build with")
		flags.StringVar(&opts.versions, "versions", ".config/versions.json", "versions.json")
	} else {
		flags.StringVar(&opts.std, "std", "", "std.tar.zst to check")
		flags.StringVar(&opts.record, "record", "", "std.json written beside it")
	}

	err := flags.Parse(args)
	if err != nil {
		return nil, fmt.Errorf("flags: %w", err)
	}

	if mode == buildMode && (opts.rtly == "" || opts.version == "") {
		return nil, fmt.Errorf("%w: -rtly and -version are required", ErrStd)
	}

	if mode == checkMode && (opts.std == "" || opts.record == "") {
		return nil, fmt.Errorf("%w: -std and -record are required", ErrStd)
	}

	opts.work, err = filepath.Abs(opts.work)
	if err != nil {
		return nil, fmt.Errorf("work folder: %w", err)
	}

	return opts, nil
}

// prepare installs the pinned rtly and the toolchain for it into the work folder.
func prepare(ctx context.Context, work, rtly string, first ...string) error {
	bin := filepath.Join(work, "bin")
	number := strings.TrimPrefix(rtly, "v")

	err := command(ctx, "", []string{"GOBIN=" + bin}, "go", "install",
		"-ldflags=-X=main.version="+number, "github.com/rattlery/rtly/cmd/rtly@v"+number)
	if err != nil {
		return err
	}

	paths := slices.Concat(first, []string{bin, os.Getenv("PATH")})

	err = os.Setenv("PATH", strings.Join(paths, string(os.PathListSeparator)))
	if err != nil {
		return fmt.Errorf("set PATH: %w", err)
	}

	return command(ctx, work, nil, "rtly", "toolchain", "install")
}

// demo makes the project that both modes build, and gives its folder.
func demo(ctx context.Context, parent, version string) (string, error) {
	err := os.MkdirAll(parent, dirMode)
	if err != nil {
		return "", fmt.Errorf("project folder: %w", err)
	}

	project := filepath.Join(parent, "demo")

	err = command(ctx, parent, nil,
		"rtly", "new", "github.com/example/demo", "--license", "Apache-2.0")
	if err != nil {
		return "", err
	}

	err = command(ctx, project, nil, "rtly", "toolchain", "pin", version)
	if err != nil {
		return "", err
	}

	return project, command(ctx, project, nil, "rtly", "toolchain", "install")
}

// bazelTest builds the project with nothing but the named disk cache.
func bazelTest(
	ctx context.Context, opts *options, project, root, cache string, extra ...string,
) error {
	// No system or home rc file, so nothing but this build reads or fills the cache.
	start := []string{"--nosystem_rc", "--nohome_rc", "--output_user_root=" + root}
	test := []string{
		"test", "//...", fmt.Sprintf("--jobs=%d", opts.jobs),
		"--disk_cache=" + cache, "--remote_cache=",
	}

	err := command(ctx, project, nil, "bazel", slices.Concat(start, test, extra)...)

	stop := slices.Concat(start, []string{"shutdown"})

	return errors.Join(err, command(ctx, project, nil, "bazel", stop...))
}

func command(ctx context.Context, dir string, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the operator's own arguments
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, os.Stderr, os.Stderr

	cmd.Env = append(os.Environ(), env...)

	start := time.Now()

	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}

	took := time.Since(start).Round(time.Second)
	log.Printf("TIME %s %s: %s", name, strings.Join(args, " "), took)

	return nil
}

func currentUser() (string, error) {
	got, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("current user: %w", err)
	}

	return got.Username, nil
}

func readRecord(name string) (*record, error) {
	data, err := os.ReadFile(name) //nolint:gosec // a path the operator names
	if err != nil {
		return nil, fmt.Errorf("read record: %w", err)
	}

	got := new(record)

	err = json.Unmarshal(data, got)
	if err != nil {
		return nil, fmt.Errorf("read record: %w", err)
	}

	return got, nil
}
