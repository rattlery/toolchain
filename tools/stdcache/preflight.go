package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	// The Bazel that rtly new pins.
	bazelVersion = "9.3.1"
	gigabyte     = 1_000_000_000
	buildNeeds   = 40
	checkNeeds   = 20
)

// preflight fails before anything is downloaded or built.
func preflight(ctx context.Context, bazel string, gigabytes uint64, dirs ...string) error {
	_, err := exec.LookPath("gcc")
	if err != nil {
		return fmt.Errorf("%w: gcc is missing: apt-get install -y gcc", ErrStd)
	}

	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil || !hasAVX2(string(info)) {
		return fmt.Errorf("%w: this needs an x86-64 Linux CPU with AVX2", ErrStd)
	}

	err = bazelIs(ctx, bazel)
	if err != nil {
		return err
	}

	for _, dir := range dirs {
		err = hasFree(ctx, dir, gigabytes)
		if err != nil {
			return err
		}
	}

	return nil
}

func hasAVX2(info string) bool {
	return slices.Contains(strings.Fields(info), "avx2")
}

// bazelIs asks inside a workspace that pins the version, as Bazelisk then fetches it.
func bazelIs(ctx context.Context, version string) error {
	dir, err := os.MkdirTemp("", "stdcache-bazel-*")
	if err != nil {
		return fmt.Errorf("bazel version: %w", err)
	}

	defer os.RemoveAll(dir) //nolint:errcheck // two small files

	for name, body := range map[string]string{"MODULE.bazel": "", ".bazelversion": version} {
		err = os.WriteFile(filepath.Join(dir, name), []byte(body), fileMode)
		if err != nil {
			return fmt.Errorf("bazel version: %w", err)
		}
	}

	got, err := bazelSays(ctx, dir)
	if err != nil || got != version {
		return fmt.Errorf(
			"%w: need Bazel %s as \"bazel\" on PATH (install Bazelisk under that name), got %q",
			ErrStd, version, got)
	}

	return nil
}

func bazelSays(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "bazel", "--version")
	cmd.Dir, cmd.Stderr = dir, os.Stderr

	printed, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("bazel version: %w", err)
	}

	return strings.TrimPrefix(strings.TrimSpace(string(printed)), "bazel "), nil
}

func hasFree(ctx context.Context, dir string, gigabytes uint64) error {
	//nolint:gosec // a folder the operator names
	printed, err := exec.CommandContext(ctx, "df", "-B1", "--output=avail", dir).Output()
	if err != nil {
		return fmt.Errorf("free disk of %s: %w", dir, err)
	}

	fields := strings.Fields(string(printed))

	free, err := strconv.ParseUint(fields[len(fields)-1], 10, 64)
	if err != nil {
		return fmt.Errorf("free disk of %s: %w", dir, err)
	}

	if free < gigabytes*gigabyte {
		return fmt.Errorf("%w: %s has %d GB free, this needs %d GB",
			ErrStd, dir, free/gigabyte, gigabytes)
	}

	return nil
}

// machineID hashes the id, which its manual page asks to keep private.
func machineID(name string) (string, error) {
	data, err := os.ReadFile(name) //nolint:gosec // the system's own file
	if err != nil {
		return "", fmt.Errorf("machine id: %w", err)
	}

	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", fmt.Errorf("%w: %s is empty", ErrStd, name)
	}

	sum := sha256.Sum256([]byte("rattlery stdcache " + id))

	return hex.EncodeToString(sum[:]), nil
}
