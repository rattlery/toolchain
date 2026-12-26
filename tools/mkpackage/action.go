package main

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// Field numbers of ActionResult, Tree and what they hold, from Bazel's remote execution API.
const (
	resultFile     = 2
	resultFolder   = 3
	resultStdout   = 6
	resultStderr   = 8
	resultFileLink = 10
	resultDirLink  = 11
	resultLink     = 12
	resultMetadata = 9
	outputPath     = 1
	fileDigest     = 2
	fileExecutable = 4
	folderTree     = 3
	folderSorted   = 4
	digestHash     = 1
	digestSize     = 2
	treeRoot       = 1
	treeChild      = 2
	directoryFile  = 1
	directoryDir   = 2
	nodeName       = 1
	nodeDigest     = 2
	stampSeconds   = 1
	stampNanos     = 2
)

// rule says how often a field may come and as what: bytes once, bytes repeated or one number.
type rule int

const (
	once rule = iota
	many
	integer
)

type digest struct {
	hash string
	size uint64
}

func (d digest) String() string { return d.hash + "/" + strconv.FormatUint(d.size, 10) }

type field struct {
	bytes  []byte
	number uint64
	kind   protowire.Type
}

// message gives the fields of one protobuf message by their number.
func message(data []byte) (map[protowire.Number][]field, error) {
	fields := map[protowire.Number][]field{}

	for len(data) > 0 {
		number, kind, used := protowire.ConsumeTag(data)
		if used < 0 {
			return nil, fmt.Errorf(
				"%w: not an action result: %w",
				ErrStd,
				protowire.ParseError(used),
			)
		}

		data = data[used:]

		got := field{bytes: nil, number: 0, kind: kind}

		switch kind {
		case protowire.BytesType:
			got.bytes, used = protowire.ConsumeBytes(data)
		case protowire.VarintType:
			got.number, used = protowire.ConsumeVarint(data)
		case protowire.Fixed32Type,
			protowire.Fixed64Type,
			protowire.StartGroupType,
			protowire.EndGroupType:
			used = protowire.ConsumeFieldValue(number, kind, data)
		default:
			used = -1
		}

		if used < 0 {
			return nil, fmt.Errorf(
				"%w: not an action result: %w",
				ErrStd,
				protowire.ParseError(used),
			)
		}

		data = data[used:]

		fields[number] = append(fields[number], got)
	}

	return fields, nil
}

// expect reads a message that may hold these fields and no others.
func expect(
	data []byte,
	rules map[protowire.Number]rule,
) (map[protowire.Number][]field, error) {
	fields, err := message(data)
	if err != nil {
		return nil, err
	}

	for number, found := range fields {
		want, known := rules[number]

		kind := protowire.BytesType
		if want == integer {
			kind = protowire.VarintType
		}

		if !known || (want != many && len(found) > 1) ||
			slices.ContainsFunc(found, func(one field) bool { return one.kind != kind }) {
			return nil, fmt.Errorf("%w: unexpected field %d", ErrStd, number)
		}
	}

	return fields, nil
}

func text(fields []field) string {
	if len(fields) == 0 {
		return ""
	}

	return string(fields[len(fields)-1].bytes)
}

func number(fields []field) uint64 {
	if len(fields) == 0 {
		return 0
	}

	return fields[len(fields)-1].number
}

func parseDigest(fields []field) (digest, error) {
	if len(fields) != 1 {
		return digest{}, fmt.Errorf("%w: a digest is missing", ErrStd)
	}

	inner, err := expect(
		fields[0].bytes,
		map[protowire.Number]rule{digestHash: once, digestSize: integer},
	)
	if err != nil {
		return digest{}, err
	}

	got := digest{hash: text(inner[digestHash]), size: number(inner[digestSize])}
	if !entryName.MatchString(got.hash) {
		return digest{}, fmt.Errorf("%w: digest %q", ErrStd, got.hash)
	}

	return got, nil
}

// outputPaths reads only the paths, to tell the shared entries from the user's own.
func outputPaths(data []byte) ([]string, error) {
	fields, err := message(data)
	if err != nil {
		return nil, err
	}

	var found []string

	for _, kind := range []protowire.Number{
		resultFile, resultFolder, resultFileLink, resultDirLink, resultLink,
	} {
		for _, one := range fields[kind] {
			inner, innerErr := message(one.bytes)
			if innerErr != nil {
				return nil, innerErr
			}

			found = append(found, text(inner[outputPath]))
		}
	}

	return found, nil
}

// parseAction refuses all but successful, silent outputs and the times Bazel records for them.
func parseAction(data []byte) (*action, error) {
	fields, err := expect(data, map[protowire.Number]rule{
		resultFile: many, resultFolder: many, resultMetadata: once,
		resultStdout: once, resultStderr: once,
	})
	if err != nil {
		return nil, err
	}

	err = checkSilent(fields[resultStdout], fields[resultStderr])
	if err != nil {
		return nil, err
	}

	got := &action{outputs: map[string]string{}, blobs: nil, trees: nil}

	for _, one := range fields[resultFile] {
		err = got.addFile(one.bytes)
		if err != nil {
			return nil, err
		}
	}

	for _, one := range fields[resultFolder] {
		err = got.addFolder(one.bytes)
		if err != nil {
			return nil, err
		}
	}

	for _, one := range fields[resultMetadata] {
		err = checkTimes(one.bytes)
		if err != nil {
			return nil, err
		}
	}

	return got, nil
}

// Bazel names the empty blob for an action that printed nothing.
func checkSilent(streams ...[]field) error {
	for _, stream := range streams {
		if len(stream) == 0 {
			continue
		}

		printed, err := parseDigest(stream)
		if err != nil {
			return err
		}

		if printed != (digest{hash: emptyHash, size: 0}) {
			return fmt.Errorf("%w: an action printed output", ErrStd)
		}
	}

	return nil
}

func checkTimes(data []byte) error {
	// Worker start and end, execution start and end: all that Bazel sets.
	times, err := expect(data, map[protowire.Number]rule{3: once, 4: once, 7: once, 8: once})
	if err != nil {
		return err
	}

	for _, found := range times {
		_, err = expect(
			found[0].bytes,
			map[protowire.Number]rule{stampSeconds: integer, stampNanos: integer},
		)
		if err != nil {
			return err
		}
	}

	return nil
}

func (a *action) add(name, value string) error {
	if !sharedOutput.MatchString(name) || path.Clean(name) != name {
		return fmt.Errorf("%w: outputs both inside and outside the toolchain", ErrStd)
	}

	if _, ok := a.outputs[name]; ok {
		return fmt.Errorf("%w: output %q is listed twice", ErrStd, name)
	}

	a.outputs[name] = value

	return nil
}

func (a *action) addFile(data []byte) error {
	file, err := expect(data, map[protowire.Number]rule{
		outputPath: once, fileDigest: once, fileExecutable: integer,
	})
	if err != nil {
		return err
	}

	found, err := parseDigest(file[fileDigest])
	if err != nil {
		return err
	}

	a.blobs = append(a.blobs, found)

	return a.add(
		text(file[outputPath]),
		found.String()+" "+strconv.FormatUint(number(file[fileExecutable]), 10),
	)
}

func (a *action) addFolder(data []byte) error {
	folder, err := expect(data, map[protowire.Number]rule{
		outputPath: once, folderTree: once, folderSorted: integer,
	})
	if err != nil {
		return err
	}

	tree, err := parseDigest(folder[folderTree])
	if err != nil {
		return err
	}

	a.trees = append(a.trees, tree)

	return a.add(
		text(folder[outputPath]),
		tree.String()+" "+strconv.FormatUint(number(folder[folderSorted]), 10),
	)
}

func treeFiles(data []byte) ([]digest, error) {
	tree, err := expect(data, map[protowire.Number]rule{treeRoot: once, treeChild: many})
	if err != nil {
		return nil, err
	}

	var found []digest

	for _, directory := range append(tree[treeRoot], tree[treeChild]...) {
		files, dirErr := directoryFiles(directory.bytes)
		if dirErr != nil {
			return nil, dirErr
		}

		found = append(found, files...)
	}

	return found, nil
}

func takeName(names map[string]bool, name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fmt.Errorf("%w: %q is no file name", ErrStd, name)
	}

	if names[name] {
		return fmt.Errorf("%w: %q is listed twice in a folder", ErrStd, name)
	}

	names[name] = true

	return nil
}

func directoryFiles(data []byte) ([]digest, error) {
	directory, err := expect(
		data,
		map[protowire.Number]rule{directoryFile: many, directoryDir: many},
	)
	if err != nil {
		return nil, err
	}

	names := map[string]bool{}
	node := func(data []byte, rules map[protowire.Number]rule) (digest, error) {
		fields, nodeErr := expect(data, rules)
		if nodeErr != nil {
			return digest{}, nodeErr
		}

		nameErr := takeName(names, text(fields[nodeName]))
		if nameErr != nil {
			return digest{}, nameErr
		}

		return parseDigest(fields[nodeDigest])
	}

	var found []digest

	for _, file := range directory[directoryFile] {
		got, nodeErr := node(file.bytes, map[protowire.Number]rule{
			nodeName: once, nodeDigest: once, fileExecutable: integer,
		})
		if nodeErr != nil {
			return nil, nodeErr
		}

		found = append(found, got)
	}

	for _, folder := range directory[directoryDir] {
		_, nodeErr := node(
			folder.bytes,
			map[protowire.Number]rule{nodeName: once, nodeDigest: once},
		)
		if nodeErr != nil {
			return nil, nodeErr
		}
	}

	return found, nil
}
