package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// No entry or tree of the standard library comes near this.
const maxMessage = 16 << 20

var memberName = regexp.MustCompile(`^(?:ac|cas)/([0-9a-f]{2})/([0-9a-f]{64})$`)

type contents struct {
	sizes map[string]uint64
	named map[string]uint64
	trees map[string]bool
	last  string
	total int64
}

// verifyStd runs the package build's checks on a file that no version pins yet.
func verifyStd(record, name string) error {
	data, err := os.ReadFile(record) //nolint:gosec // a path the operator names
	if err != nil {
		return fmt.Errorf("%w: -record: %w", ErrStd, err)
	}

	var made struct {
		Std            *stdInfo `json:"std"`
		CompilerSHA256 string   `json:"compilerSha256"`
	}

	err = json.Unmarshal(data, &made)
	if err != nil || made.Std == nil {
		return fmt.Errorf("%w: %s is no build record", ErrStd, record)
	}

	rel := new(release)
	rel.RattleSHA256, rel.Std = made.CompilerSHA256, made.Std

	return checkStd(rel, name)
}

// checkInside wants what rtly wants: plain files in order, only entries of the toolchain,
// every blob they name and no other, the version's compiler and the pinned unpacked size.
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

	got := &contents{
		sizes: map[string]uint64{}, named: map[string]uint64{}, trees: map[string]bool{},
		last: "", total: 0,
	}

	err = got.read(tar.NewReader(unzip))
	if err != nil {
		return err
	}

	after, err := io.Copy(io.Discard, io.LimitReader(unzip, 1))
	if err != nil || after > 0 {
		return fmt.Errorf("%w: the file holds more than its files", ErrStd)
	}

	if got.total != rel.Std.UnpackedSize {
		return fmt.Errorf(
			"%w: it unpacks to %d bytes, versions.json says %d",
			ErrStd, got.total, rel.Std.UnpackedSize,
		)
	}

	return got.complete(entryPath(casDir, compiler))
}

func (c *contents) read(reader *tar.Reader) error {
	for {
		head, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read std: %w", err)
		}

		err = c.add(head, reader)
		if err != nil {
			return fmt.Errorf("std member %q: %w", head.Name, err)
		}
	}
}

func plain(head *tar.Header) bool {
	return head.Typeflag == tar.TypeReg && head.Format == tar.FormatUSTAR &&
		head.Mode == fileMode && head.Uid == 0 && head.Gid == 0 &&
		head.Uname == "" && head.Gname == "" && head.ModTime.Unix() == 0
}

func (c *contents) add(head *tar.Header, data io.Reader) error {
	match := memberName.FindStringSubmatch(head.Name)
	if !plain(head) || match == nil || !strings.HasPrefix(match[2], match[1]) ||
		head.Name <= c.last {
		return fmt.Errorf("%w: not a cache file in its place", ErrStd)
	}

	c.last = head.Name
	c.total += head.Size
	c.sizes[head.Name] = uint64(head.Size) //nolint:gosec // tar refuses a negative size

	// Entries sort before blobs, so every tree is known by the time its blob comes.
	if strings.HasPrefix(head.Name, acDir+"/") {
		return c.entry(head, data)
	}

	return c.blob(head, data, match[2])
}

func (c *contents) blob(head *tar.Header, data io.Reader, want string) error {
	sum := sha256.New()

	var kept bytes.Buffer

	// A tree left unread would leave its files unchecked.
	if c.trees[head.Name] && head.Size > maxMessage {
		return fmt.Errorf("%w: too large for an output folder", ErrStd)
	}

	into := io.Writer(sum)
	if c.trees[head.Name] {
		into = io.MultiWriter(sum, &kept)
	}

	_, err := io.Copy(into, data)
	if err != nil {
		return fmt.Errorf("read std: %w", err)
	}

	if hex.EncodeToString(sum.Sum(nil)) != want {
		return fmt.Errorf("%w: its content does not match its name", ErrStd)
	}

	if !c.trees[head.Name] {
		return nil
	}

	inside, err := treeFiles(kept.Bytes())
	if err != nil {
		return err
	}

	c.name(inside...)

	return nil
}

func (c *contents) entry(head *tar.Header, reader io.Reader) error {
	if head.Size > maxMessage {
		return fmt.Errorf("%w: too large for an entry", ErrStd)
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read std: %w", err)
	}

	bare, err := dropMetadata(data)
	if err != nil || !bytes.Equal(bare, data) {
		return fmt.Errorf("%w: the entry holds execution metadata or is broken", ErrStd)
	}

	got, err := parseAction(data)
	if err != nil {
		return err
	}

	if len(got.outputs) == 0 {
		return fmt.Errorf("%w: the entry has no output", ErrStd)
	}

	c.name(got.blobs...)
	c.name(got.trees...)

	for _, tree := range got.trees {
		c.trees[entryPath(casDir, tree.hash)] = true
	}

	return nil
}

func (c *contents) name(blobs ...digest) {
	for _, blob := range blobs {
		if blob.hash != emptyHash || blob.size != 0 {
			c.named[entryPath(casDir, blob.hash)] = blob.size
		}
	}
}

// complete wants every named blob at its size, the compiler, and no blob beside these.
func (c *contents) complete(compiler string) error {
	if _, ok := c.sizes[compiler]; !ok {
		return fmt.Errorf("%w: the file was not built with %s", ErrStd, path.Base(compiler))
	}

	for name, size := range c.named {
		if held, ok := c.sizes[name]; !ok || held != size {
			return fmt.Errorf("%w: it lacks %s at the size an entry names", ErrStd, name)
		}
	}

	return c.nothingElse(compiler)
}

func (c *contents) nothingElse(compiler string) error {
	names := slices.Sorted(maps.Keys(c.sizes))
	for _, name := range names {
		_, named := c.named[name]
		if !named && name != compiler && strings.HasPrefix(name, casDir+"/") {
			return fmt.Errorf("%w: no entry names %s", ErrStd, name)
		}
	}

	if len(names) == 0 || !strings.HasPrefix(names[0], acDir+"/") {
		return fmt.Errorf("%w: the file holds no entry", ErrStd)
	}

	return nil
}
