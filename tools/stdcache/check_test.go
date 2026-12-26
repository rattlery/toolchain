package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func packed(t *testing.T, name, body string) string {
	t.Helper()

	var out bytes.Buffer

	zip, err := zstd.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}

	writer := tar.NewWriter(zip)
	head := new(tar.Header)
	head.Typeflag, head.Name, head.Size = tar.TypeReg, name, int64(len(body))

	err = writer.WriteHeader(head)
	if err == nil {
		_, err = writer.Write([]byte(body))
	}

	err = errors.Join(err, writer.Close(), zip.Close())
	if err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), stdFile)

	err = os.WriteFile(file, out.Bytes(), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return file
}

func TestUnpackLaysOutTheCache(t *testing.T) {
	t.Parallel()

	sum := sha256.Sum256([]byte("blob"))
	key := hex.EncodeToString(sum[:])
	name := "cas/" + key[:2] + "/" + key
	dir := filepath.Join(t.TempDir(), "std")

	err := unpack(packed(t, name, "blob"), dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a file of this test
	if err != nil || string(got) != "blob" {
		t.Fatalf("got %q and %v", got, err)
	}

	for what, file := range map[string]string{
		"wrong content": packed(t, name, "other"),
		"outside":       packed(t, "../escape", "blob"),
	} {
		err = unpack(file, filepath.Join(t.TempDir(), "std"))
		if !errors.Is(err, ErrStd) {
			t.Errorf("%s: got %v, want ErrStd", what, err)
		}
	}
}

func spawned(output, runner, key string) string {
	return fmt.Sprintf(`{"listedOutputs":["bazel-out/k8-fastbuild/bin/%s"],"runner":%q,
		"cacheHit":%t,"digest":{"hash":%q}}`, output, runner, runner == "disk cache hit", key)
}

func TestEveryEntryAndActionMustHit(t *testing.T) {
	t.Parallel()

	hit := spawned("external/rattle+/a", "disk cache hit", "a")
	ran := spawned("external/rattle+/b", "linux-sandbox", "b")
	own := spawned("demo", "linux-sandbox", "c")

	err := allHits(strings.NewReader(hit+own), []string{"a"})
	if err != nil {
		t.Fatal(err)
	}

	for what, log := range map[string]string{
		"one ran": hit + ran, "one absent": hit, "another entry": hit + hit,
	} {
		err = allHits(strings.NewReader(log), []string{"a", "b"})
		if !errors.Is(err, ErrStd) {
			t.Errorf("%s: got %v, want ErrStd", what, err)
		}
	}
}

func TestTheBuilderCannotCheckItsOwnFile(t *testing.T) {
	t.Parallel()

	idFile := filepath.Join(t.TempDir(), "machine-id")

	err := os.WriteFile(idFile, []byte("abc\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	mine, err := machineID(idFile)
	if err != nil {
		t.Fatal(err)
	}

	want := &record{
		Std: stdInfo{
			SHA256:       "",
			Size:         0,
			UnpackedSize: 0,
		},
		Version:        "1.2.3",
		CompilerSHA256: "",
		Rtly:           "",
		Bazel:          "",
		CPU:            "c",
		User:           "u",
		Machine:        mine,
	}
	for _, machine := range []string{mine, ""} {
		want.Machine = machine

		_, err = otherMachine(want, idFile)
		if !errors.Is(err, ErrStd) {
			t.Errorf("machine %q: got %v, want ErrStd", machine, err)
		}
	}
}
