package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func buildStd(ctx context.Context, opts *options, stdout io.Writer) error {
	compiler, err := compilerOf(opts.versions, opts.version)
	if err != nil {
		return err
	}

	err = preflight(ctx, bazelVersion, buildNeeds, filepath.Dir(opts.work))
	if err != nil {
		return err
	}

	err = os.Mkdir(opts.work, dirMode)
	if err != nil {
		return fmt.Errorf("work folder: %w", err)
	}

	err = prepare(ctx, opts.work, opts.rtly)
	if err != nil {
		return err
	}

	var caches, projects [2]string

	for idx, name := range []string{"first", "second"} {
		caches[idx] = filepath.Join(opts.work, name, "cache")

		projects[idx], err = buildOnce(ctx, opts, filepath.Join(opts.work, name), caches[idx])
		if err != nil {
			return err
		}
	}

	_, err = os.Stat(filepath.Join(caches[0], "cas", compiler[:2], compiler))
	if err != nil {
		return fmt.Errorf("%w: the build did not use rattle %s: %w", ErrStd, compiler, err)
	}

	got, err := pack(ctx, opts, caches)
	if err != nil {
		return err
	}

	got.CompilerSHA256 = "sha256:" + compiler

	err = describe(ctx, got, projects[0])
	if err != nil {
		return err
	}

	return writeRecord(filepath.Join(opts.work, "std.json"), got, stdout)
}

func buildOnce(ctx context.Context, opts *options, folder, cache string) (string, error) {
	project, err := demo(ctx, filepath.Join(folder, "project"), opts.version)
	if err != nil {
		return "", err
	}

	invocation, err := os.ReadFile("/proc/sys/kernel/random/uuid")
	if err != nil {
		return "", fmt.Errorf("invocation id: %w", err)
	}

	err = bazelTest(ctx, opts, project, filepath.Join(folder, "bazel"), cache,
		"--invocation_id="+strings.TrimSpace(string(invocation)))
	if err != nil {
		return "", err
	}

	name := filepath.Join(cache, "invocation_id")

	err = os.WriteFile(name, invocation, fileMode) //nolint:gosec // a folder of this run
	if err != nil {
		return "", fmt.Errorf("invocation id: %w", err)
	}

	return project, nil
}

type versionPin struct {
	Version      string `json:"version"`
	RattleSHA256 string `json:"rattleSha256"`
}

type versionPins struct {
	Versions []versionPin `json:"versions"`
}

func compilerOf(versions, version string) (string, error) {
	data, err := os.ReadFile(versions) //nolint:gosec // a path the operator names
	if err != nil {
		return "", fmt.Errorf("read versions: %w", err)
	}

	var file versionPins

	err = json.Unmarshal(data, &file)
	if err != nil {
		return "", fmt.Errorf("read versions: %w", err)
	}

	for _, rel := range file.Versions {
		sum := strings.TrimPrefix(rel.RattleSHA256, "sha256:")
		if rel.Version == version && len(sum) > 2 {
			return sum, nil
		}
	}

	return "", fmt.Errorf("%w: no rattle hash for version %s in %s", ErrStd, version, versions)
}

// pack has mkpackage compare the two caches and write the file.
func pack(ctx context.Context, opts *options, caches [2]string) (*record, error) {
	//nolint:gosec // folders of this run
	cmd := exec.CommandContext(ctx, "go", "run", "./tools/mkpackage", "std",
		"-first", caches[0], "-second", caches[1],
		"-actions", strconv.Itoa(opts.actions), "-out", filepath.Join(opts.work, stdFile))
	cmd.Stderr = os.Stderr

	printed, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pack: %w", err)
	}

	got := new(record)
	got.Version, got.Rtly = opts.version, strings.TrimPrefix(opts.rtly, "v")

	_, object, _ := strings.Cut(string(printed), "\n")

	err = json.Unmarshal([]byte(object), &got.Std)
	if err != nil {
		return nil, fmt.Errorf("pack: mkpackage printed %q: %w", printed, err)
	}

	return got, nil
}

// describe notes the machine and the Bazel the file was made with.
func describe(ctx context.Context, got *record, project string) error {
	version, err := bazelSays(ctx, project)
	if err != nil {
		return err
	}

	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return fmt.Errorf("CPU model: %w", err)
	}

	got.Machine, err = machineID(machineFile)
	if err != nil {
		return err
	}

	got.Bazel = version
	got.CPU = cpuModel(string(info))
	got.User, err = currentUser()

	return err
}

func cpuModel(info string) string {
	for line := range strings.Lines(info) {
		name, value, _ := strings.Cut(line, ":")
		if strings.TrimSpace(name) == "model name" {
			return strings.TrimSpace(value)
		}
	}

	return "unknown"
}

func writeRecord(name string, got *record, stdout io.Writer) error {
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		return fmt.Errorf("write record: %w", err)
	}

	err = os.WriteFile(name, append(data, '\n'), fileMode)
	if err != nil {
		return fmt.Errorf("write record: %w", err)
	}

	_, err = fmt.Fprintln(stdout, string(data))
	if err != nil {
		return fmt.Errorf("print record: %w", err)
	}

	return nil
}
