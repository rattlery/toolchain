package main

import (
	"fmt"
	"strconv"

	"google.golang.org/protobuf/encoding/protowire"
)

// Field numbers of ActionResult, Tree and what they hold, from Bazel's remote execution API.
const (
	resultFile     = 2
	resultFolder   = 3
	resultExit     = 4
	resultStdout   = 6
	resultStderr   = 8
	resultFileLink = 10
	resultDirLink  = 11
	resultLink     = 12
	outputPath     = 1
	fileDigest     = 2
	fileExecutable = 4
	folderTree     = 3
	folderRoot     = 5
	linkTarget     = 2
	digestHash     = 1
	digestSize     = 2
	treeRoot       = 1
	treeChild      = 2
	directoryFile  = 1
	exitKey        = "exit code"
)

type digest struct {
	hash string
	size uint64
}

func (d digest) String() string { return d.hash + "/" + strconv.FormatUint(d.size, 10) }

type field struct {
	bytes  []byte
	number uint64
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

		var got field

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

func digests(fields []field) ([]digest, error) {
	found := make([]digest, 0, len(fields))

	for _, one := range fields {
		inner, err := message(one.bytes)
		if err != nil {
			return nil, err
		}

		found = append(
			found,
			digest{hash: text(inner[digestHash]), size: number(inner[digestSize])},
		)
	}

	return found, nil
}

func parseAction(data []byte) (*action, error) {
	fields, err := message(data)
	if err != nil {
		return nil, err
	}

	got := &action{
		outputs: map[string]string{exitKey: strconv.FormatUint(number(fields[resultExit]), 10)},
		blobs:   nil,
		trees:   nil,
	}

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

	err = got.addRest(fields)
	if err != nil {
		return nil, err
	}

	return got, nil
}

func (a *action) addRest(fields map[protowire.Number][]field) error {
	for _, kind := range []protowire.Number{resultFileLink, resultDirLink, resultLink} {
		for _, one := range fields[kind] {
			link, err := message(one.bytes)
			if err != nil {
				return err
			}

			a.outputs[text(link[outputPath])] = "link to " + text(link[linkTarget])
		}
	}

	for _, kind := range []protowire.Number{resultStdout, resultStderr} {
		logs, err := digests(fields[kind])
		if err != nil {
			return err
		}

		a.blobs = append(a.blobs, logs...)
	}

	return nil
}

func (a *action) addFile(data []byte) error {
	file, err := message(data)
	if err != nil {
		return err
	}

	found, err := digests(file[fileDigest])
	if err != nil {
		return err
	}

	if len(found) != 1 {
		return fmt.Errorf("%w: an output file has no digest", ErrStd)
	}

	a.outputs[text(file[outputPath])] = found[0].String() + " " +
		strconv.FormatUint(number(file[fileExecutable]), 10)
	a.blobs = append(a.blobs, found[0])

	return nil
}

func (a *action) addFolder(data []byte) error {
	folder, err := message(data)
	if err != nil {
		return err
	}

	trees, err := digests(folder[folderTree])
	if err != nil {
		return err
	}

	roots, err := digests(folder[folderRoot])
	if err != nil {
		return err
	}

	if len(trees) != 1 {
		return fmt.Errorf("%w: an output folder has no tree", ErrStd)
	}

	a.outputs[text(folder[outputPath])] = trees[0].String()
	a.trees = append(a.trees, trees[0])
	a.blobs = append(a.blobs, roots...)

	return nil
}

func treeFiles(data []byte) ([]digest, error) {
	tree, err := message(data)
	if err != nil {
		return nil, err
	}

	var found []digest

	for _, directory := range append(tree[treeRoot], tree[treeChild]...) {
		inner, dirErr := message(directory.bytes)
		if dirErr != nil {
			return nil, dirErr
		}

		for _, file := range inner[directoryFile] {
			node, nodeErr := message(file.bytes)
			if nodeErr != nil {
				return nil, nodeErr
			}

			blobs, blobErr := digests(node[fileDigest])
			if blobErr != nil {
				return nil, blobErr
			}

			found = append(found, blobs...)
		}
	}

	return found, nil
}
