// Command mkpackage builds the toolchain package archive and claims file from a verified bundle and source.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing/fstest"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/rattlery/core/archive"
	"github.com/rattlery/core/manifest"
)

const (
	packageName   = "github.com/rattlery/rattle-toolchain"
	description   = "Rattle toolchain for x86-64 Linux with AVX2: rattle and antt, built from the upstream source"
	licence       = "Apache-2.0"
	platform      = "x86_64-linux"
	cpu           = "avx2"
	maxUnpacked   = 1 << 30
	maxLinkHops   = 8
	execMode      = 0o755
	fileMode      = 0o644
	outMode       = 0o600
	workDirMode   = 0o700
	anttPath      = "bin/antt"
	rattlePath    = "bin/rattle"
	toolchainFile = "toolchain.json"
	claimsFile    = "claims.json"
	readmeFile    = "README.md"
)

//go:embed package.md
var readme []byte

var (
	ErrBundleHash = errors.New("bundle does not match versions.json")
	ErrSourceHash = errors.New("source does not match versions.json")
	ErrNoVersion  = errors.New("version not in versions.json")
	ErrBundle     = errors.New("bundle is not usable")
)

type release struct {
	Std             *stdInfo `json:"std,omitempty"`
	Version         string   `json:"version"`
	Commit          string   `json:"commit"`
	Tree            string   `json:"tree"`
	Source          string   `json:"source"`
	Bundle          string   `json:"bundle"`
	BundleSHA256    string   `json:"bundleSha256"`
	AnttSHA256      string   `json:"anttSha256"`
	RattleSHA256    string   `json:"rattleSha256"`
	SourceSHA256    string   `json:"sourceSha256,omitempty"`
	SourceDateEpoch int64    `json:"sourceDateEpoch"`
}

type versionsFile struct {
	Versions []release `json:"versions"`
}

type toolchainInfo struct {
	Std             *stdInfo `json:"std,omitempty"`
	Commit          string   `json:"commit"`
	Tree            string   `json:"tree"`
	Source          string   `json:"source"`
	Platform        string   `json:"platform"`
	CPU             string   `json:"cpu"`
	Antt            string   `json:"antt"`
	Rattle          string   `json:"rattle"`
	SourceDateEpoch int64    `json:"sourceDateEpoch"`
}

func main() {
	log.SetFlags(0)

	err := run(os.Args[1:], os.Stdout)
	if err != nil {
		log.Fatalf("mkpackage: %v", err)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == stdFlag {
		return runStd(args[1:], stdout)
	}

	return runPackage(args, stdout)
}

func runPackage(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("mkpackage", flag.ContinueOnError)
	versions := flags.String("versions", ".config/versions.json", "versions.json to check against")
	version := flags.String("version", "", "package version to build")
	bundle := flags.String("bundle", "", "bundle .tar.zst")
	source := flags.String(
		"source",
		"",
		"upstream source .tar.gz, for a version that pins sourceSha256",
	)
	std := flags.String(stdFlag, "", "std.tar.zst to check against versions.json")
	out := flags.String("out", "", "package archive to write (.tar.gz), with claims.json beside it")

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("flags: %w", err)
	}

	if *version == "" || *bundle == "" || *out == "" {
		return fmt.Errorf("%w: -version, -bundle and -out are required", ErrBundle)
	}

	rel, err := pinnedRelease(*versions, *version, *std)
	if err != nil {
		return err
	}

	packed, err := build(rel, *bundle, *source)
	if err != nil {
		return err
	}

	err = os.WriteFile(*out, packed.data, outMode)
	if err != nil {
		return fmt.Errorf("write package: %w", err)
	}

	err = writeClaims(context.Background(), rel, filepath.Join(filepath.Dir(*out), claimsFile))
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(stdout, packed.hash)
	if err != nil {
		return fmt.Errorf("print hash: %w", err)
	}

	return nil
}

func pinnedRelease(versionsPath, version, std string) (*release, error) {
	rel, err := loadRelease(versionsPath, version)
	if err != nil {
		return nil, err
	}

	return rel, checkStd(rel, std)
}

func loadRelease(versionsPath, version string) (*release, error) {
	raw, err := os.ReadFile(versionsPath) //nolint:gosec // a path the operator names
	if err != nil {
		return nil, fmt.Errorf("read versions: %w", err)
	}

	var file versionsFile

	err = json.Unmarshal(raw, &file)
	if err != nil {
		return nil, fmt.Errorf("parse versions: %w", err)
	}

	for idx := range file.Versions {
		if file.Versions[idx].Version == version {
			return &file.Versions[idx], nil
		}
	}

	return nil, fmt.Errorf("%w: %s", ErrNoVersion, version)
}

func hashFile(name string) (string, error) {
	file, err := os.Open(name) //nolint:gosec // a path the operator names
	if err != nil {
		return "", fmt.Errorf("open file: %w", err)
	}

	digest := sha256.New()

	_, err = io.Copy(digest, file)
	if err != nil {
		return "", errors.Join(fmt.Errorf("hash file: %w", err), file.Close())
	}

	var sum [sha256.Size]byte

	digest.Sum(sum[:0])

	return manifest.FormatHash(sum), errors.Join(file.Close())
}

type packedArchive struct {
	hash string
	data []byte
}

func build(rel *release, bundle, source string) (*packedArchive, error) {
	got, err := hashFile(bundle)
	if err != nil {
		return nil, err
	}

	if got != rel.BundleSHA256 {
		return nil, fmt.Errorf(
			"%w: bundle is %s, versions.json says %s",
			ErrBundleHash,
			got,
			rel.BundleSHA256,
		)
	}

	tree, err := readBundle(bundle)
	if err != nil {
		return nil, err
	}

	err = checkBinaries(tree, rel)
	if err != nil {
		return nil, err
	}

	if rel.SourceSHA256 != "" {
		err = addSource(tree, rel, source)
		if err != nil {
			return nil, err
		}
	}

	info, err := json.Marshal(toolchainInfo{
		Commit:          rel.Commit,
		Tree:            rel.Tree,
		Source:          rel.Source,
		SourceDateEpoch: rel.SourceDateEpoch,
		Platform:        platform,
		CPU:             cpu,
		Antt:            rel.AnttSHA256,
		Rattle:          rel.RattleSHA256,
		Std:             rel.Std,
	})
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", toolchainFile, err)
	}

	tree[toolchainFile] = mapFile(append(info, '\n'), fileMode)
	tree[readmeFile] = mapFile(readme, fileMode)

	return pack(tree, rel)
}

func pack(tree fstest.MapFS, rel *release) (*packedArchive, error) {
	var plain bytes.Buffer

	err := archive.Write(&plain, tree)
	if err != nil {
		return nil, fmt.Errorf("write source archive: %w", err)
	}

	source, err := archive.SourceHash(plain.Bytes())
	if err != nil {
		return nil, fmt.Errorf("hash source: %w", err)
	}

	man := manifest.Manifest{
		Name:        packageName,
		Version:     rel.Version,
		Description: description,
		License:     licence,
		Keywords:    nil,
		Toolchain:   rel.AnttSHA256,
		CacheKey:    "",
		Deps:        []manifest.Dep{},
		Files:       []manifest.File{{Role: "source", Hash: source.Hash, Size: source.Size}},
	}

	key, code := manifest.CacheKey(man)
	if code != "" {
		return nil, fmt.Errorf("manifest refused: %w", code)
	}

	man.CacheKey = key

	data, err := manifest.Encode(man)
	if err != nil {
		return nil, fmt.Errorf("manifest refused: %w", err)
	}

	tree[archive.ManifestName] = mapFile(data, fileMode)

	return compress(tree)
}

func compress(tree fstest.MapFS) (*packedArchive, error) {
	var packed bytes.Buffer

	zip, err := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("compress: %w", err)
	}

	digest := sha256.New()

	err = archive.Write(io.MultiWriter(zip, digest), tree)
	if err != nil {
		return nil, fmt.Errorf("write archive: %w", err)
	}

	err = zip.Close()
	if err != nil {
		return nil, fmt.Errorf("compress: %w", err)
	}

	return &packedArchive{
		hash: manifest.FormatHash([sha256.Size]byte(digest.Sum(nil))),
		data: packed.Bytes(),
	}, nil
}

func checkBinaries(tree fstest.MapFS, rel *release) error {
	for name, want := range map[string]string{anttPath: rel.AnttSHA256, rattlePath: rel.RattleSHA256} {
		file, found := tree[name]
		if !found || file.Mode&0o100 == 0 {
			return fmt.Errorf("%w: %s is missing or not executable", ErrBundle, name)
		}

		if got := manifest.Hash(file.Data); got != want {
			return fmt.Errorf("%w: %s is %s, versions.json says %s", ErrBundleHash, name, got, want)
		}
	}

	return nil
}

func writeClaims(ctx context.Context, rel *release, dest string) error {
	work, err := os.MkdirTemp("", "mkpackage-")
	if err != nil {
		return fmt.Errorf("claims work folder: %w", err)
	}

	defer os.RemoveAll(work) //nolint:errcheck // a leftover temp folder is harmless

	src := filepath.Join(work, "src")

	err = os.Mkdir(src, workDirMode)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, toolchainFile), nil, outMode)
	}

	if err != nil {
		return fmt.Errorf("claims work folder: %w", err)
	}

	packed := filepath.Join(work, "packed")
	//nolint:gosec // fixed program, its arguments come from the committed versions.json
	cmd := exec.CommandContext(ctx, "go", "tool", "rtly", "pack", "--prebuilt",
		"--name", packageName, "--version", rel.Version, "--description", description,
		"--license", licence, "--toolchain", rel.AnttSHA256, "--out", packed, src)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("rtly pack: %w: %s", err, bytes.TrimSpace(output))
	}

	//nolint:gosec // in the work folder
	claims, err := os.ReadFile(filepath.Join(packed, claimsFile))
	if err != nil {
		return fmt.Errorf("read claims: %w", err)
	}

	err = os.WriteFile(dest, claims, outMode) //nolint:gosec // beside the -out the operator names
	if err != nil {
		return fmt.Errorf("write claims: %w", err)
	}

	return nil
}

type link struct{ from, to string }

func mapFile(data []byte, mode fs.FileMode) *fstest.MapFile {
	return &fstest.MapFile{Data: data, Mode: mode, ModTime: time.Time{}, Sys: nil}
}

func readBundle(bundle string) (fstest.MapFS, error) {
	file, err := os.Open(bundle) //nolint:gosec // a path the operator names
	if err != nil {
		return nil, fmt.Errorf("open bundle: %w", err)
	}

	tree, err := unpack(file)

	return tree, errors.Join(err, file.Close())
}

type unpacked struct {
	tree  fstest.MapFS
	top   string
	links []link
}

func unpack(in io.Reader) (fstest.MapFS, error) {
	unzip, err := zstd.NewReader(in)
	if err != nil {
		return nil, fmt.Errorf("decompress bundle: %w", err)
	}
	defer unzip.Close()

	state, err := readTar(io.LimitReader(unzip, maxUnpacked))
	if err != nil {
		return nil, err
	}

	return state.tree, resolve(state.tree, state.links)
}

func readTar(in io.Reader) (*unpacked, error) {
	reader := tar.NewReader(in)

	head, err := reader.Next()
	if err == nil && head.Typeflag == tar.TypeXGlobalHeader {
		head, err = reader.Next()
	}

	if err != nil || head.Typeflag != tar.TypeDir {
		return nil, fmt.Errorf("%w: the archive has no top folder", ErrBundle)
	}

	state := &unpacked{
		tree:  fstest.MapFS{},
		top:   strings.TrimSuffix(head.Name, "/") + "/",
		links: nil,
	}

	for {
		head, err = reader.Next()
		if errors.Is(err, io.EOF) {
			return state, nil
		}

		if err != nil {
			return nil, fmt.Errorf("read bundle: %w", err)
		}

		err = state.add(head, reader)
		if err != nil {
			return nil, err
		}
	}
}

func (u *unpacked) add(head *tar.Header, reader io.Reader) error {
	name, ok := strings.CutPrefix(strings.TrimSuffix(head.Name, "/"), u.top)
	if !ok || !fs.ValidPath(name) {
		return fmt.Errorf("%w: entry %q is outside the bundle folder", ErrBundle, head.Name)
	}

	var err error

	switch head.Typeflag {
	case tar.TypeDir:
		u.tree[name] = mapFile(nil, fs.ModeDir|execMode)
	case tar.TypeSymlink:
		//nolint:gosec // the joined path is checked with fs.ValidPath in resolve
		u.links = append(u.links, link{from: name, to: path.Join(path.Dir(name), head.Linkname)})
	case tar.TypeReg:
		u.tree[name], err = regular(reader, head)
	default:
		err = fmt.Errorf("%w: entry %q is not a file, folder or link", ErrBundle, head.Name)
	}

	return err
}

func regular(reader io.Reader, head *tar.Header) (*fstest.MapFile, error) {
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}

	mode := fs.FileMode(fileMode)
	if head.Mode&0o100 != 0 {
		mode = execMode
	}

	return mapFile(data, mode), nil
}

func resolve(tree fstest.MapFS, links []link) error {
	targets := map[string]string{}
	for _, item := range links {
		targets[item.from] = item.to
	}

	for _, item := range links {
		target := item.to

		for hop := 0; targets[target] != "" && hop < maxLinkHops; hop++ {
			target = targets[target]
		}

		file, found := tree[target]
		if !found || !fs.ValidPath(target) || file.Mode.IsDir() {
			return fmt.Errorf(
				"%w: link %q does not lead to a file in the bundle",
				ErrBundle,
				item.from,
			)
		}

		tree[item.from] = mapFile(file.Data, file.Mode)
	}

	return nil
}
