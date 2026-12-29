package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Keep destination identity checks aligned with router-bench.
type destination struct {
	path     string
	identity pathIdentity
}

type pathIdentity struct {
	path    string
	info    os.FileInfo
	missing bool
}

func identifyInputs(paths []string) []pathIdentity {
	inputs := make([]pathIdentity, len(paths))
	for i, path := range paths {
		inputs[i] = identifyPath(path)
		// On Windows SameFile can load the identity lazily. Capture it now.
		if info := inputs[i].info; info != nil && !os.SameFile(info, info) {
			inputs[i].info = nil
		}
	}
	return inputs
}

func recheckDestinations(outputs []destination, paths []string, recorded, loaded []pathIdentity) error {
	current := identifyInputs(paths)
	if err := checkDestinations(outputs, append(append(current, recorded...), loaded...)); err != nil {
		return err
	}
	for i, input := range current {
		if input.info == nil || recorded[i].info == nil || !os.SameFile(input.info, recorded[i].info) {
			return fmt.Errorf("input %q changed since preflight", displayPath(paths[i]))
		}
	}
	return nil
}

func checkDestinations(outputs []destination, inputs []pathIdentity) error {
	seen := append([]pathIdentity(nil), inputs...)
	for i := range outputs {
		output := &outputs[i]
		if output.path == "" {
			continue
		}
		if strings.HasSuffix(output.path, "/") || strings.HasSuffix(output.path, "\\") {
			return fmt.Errorf("output %q ends with a path separator", displayPath(output.path))
		}
		current := identifyPath(output.path)
		for _, other := range seen {
			aliases, err := current.aliases(other)
			if err != nil {
				return fmt.Errorf("check output %q: %s", displayPath(output.path), scrub(err, output.path))
			}
			if aliases {
				return fmt.Errorf("output %q aliases an input or another output", displayPath(output.path))
			}
		}
		// On Windows SameFile can load the identity lazily. Capture it now.
		if current.info != nil && !os.SameFile(current.info, current.info) {
			return fmt.Errorf("check output %q: cannot determine file identity", displayPath(output.path))
		}
		output.identity = current
		seen = append(seen, current)
	}
	return nil
}

func identifyPath(path string) pathIdentity {
	info, statErr := os.Stat(path)
	resolved, err := resolveDestination(path, 0)
	if err != nil {
		// The loader or writer diagnoses inaccessible or unresolvable paths.
		resolved, _ = filepath.Abs(path)
	}
	return pathIdentity{path: resolved, info: info, missing: err == nil && errors.Is(statErr, os.ErrNotExist)}
}

func (p pathIdentity) aliases(other pathIdentity) (bool, error) {
	if p.info != nil && other.info != nil {
		return os.SameFile(p.info, other.info), nil
	}
	if p.path == "" || other.path == "" {
		return false, nil
	}
	if p.path == other.path {
		return true, nil
	}
	// Only probe names that can be resolved and are absent. Leave errors
	// for unusable destinations to their individual writes.
	if !p.missing || !other.missing {
		return false, nil
	}

	parent := filepath.Dir(p.path)
	left, leftErr := os.Stat(parent)
	right, rightErr := os.Stat(filepath.Dir(other.path))
	if leftErr != nil || rightErr != nil || !left.IsDir() || !os.SameFile(left, right) {
		return false, nil
	}

	// Probe the names on the destination filesystem without creating either output.
	probe, err := os.MkdirTemp(parent, ".context-bench-")
	if err != nil {
		return false, err
	}
	aliases, err := probeNames(probe, filepath.Base(p.path), filepath.Base(other.path))
	return aliases, errors.Join(err, os.RemoveAll(probe))
}

func probeNames(dir, first, second string) (bool, error) {
	if err := os.WriteFile(filepath.Join(dir, first), nil, 0600); err != nil {
		return false, err
	}
	_, err := os.Stat(filepath.Join(dir, second))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Resolve missing suffixes too, including links to a destination yet to be created.
func resolveDestination(path string, links int) (string, error) {
	if links > 255 {
		return "", fmt.Errorf("too many symbolic links")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return filepath.Abs(resolved)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	target, linkErr := os.Readlink(path)
	if linkErr == nil {
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		return resolveDestination(target, links+1)
	}
	dir, base := filepath.Split(strings.TrimRight(path, string(filepath.Separator)))
	if dir == "" {
		dir = "."
	}
	if base == "" || dir == path {
		return "", err
	}
	parent, err := resolveDestination(dir, links)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, base), nil
}

// Follow final symlinks before opening with O_EXCL, which would reject the
// link itself. Preserve the target spelling for the kernel's path lookup.
func destinationWritePath(path string) (string, error) {
	for links := 0; links <= 255; links++ {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		path = target
	}
	return "", fmt.Errorf("too many symbolic links")
}

func (output destination) open() (*os.File, error) {
	expected := output.identity
	changed := fmt.Errorf("destination changed since preflight")
	if expected.missing {
		// Check the supplied parent before resolving it, since cleaning the path
		// can erase a missing component followed by "..".
		parent, _ := filepath.Split(output.path)
		if parent != "" {
			if _, err := os.Stat(parent); err != nil {
				return nil, &os.PathError{Op: "open", Path: output.path, Err: errors.Unwrap(err)}
			}
		}
		path, err := destinationWritePath(output.path)
		if err != nil {
			return nil, err
		}
		resolved, err := resolveDestination(path, 0)
		if err != nil {
			return nil, err
		}
		if resolved != expected.path {
			return nil, changed
		}
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	}
	if expected.info == nil {
		return nil, fmt.Errorf("destination is inaccessible")
	}
	file, err := os.OpenFile(output.path, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil {
		if !os.SameFile(expected.info, info) {
			err = changed
		} else if info.Mode().IsRegular() {
			err = file.Truncate(0)
		}
	}
	if err != nil {
		return nil, errors.Join(output.displayError(err), output.displayError(file.Close()))
	}
	return file, nil
}

func (output destination) write(data []byte) error {
	file, err := output.open()
	if err != nil {
		return output.displayError(err)
	}
	_, err = file.Write(data)
	return errors.Join(output.displayError(err), output.displayError(file.Close()))
}

// File operations may report a resolved symlink target in their path errors.
func (output destination) displayError(err error) error {
	if pathErr, ok := err.(*os.PathError); ok {
		return &os.PathError{Op: pathErr.Op, Path: displayPath(output.path), Err: pathErr.Err}
	}
	return err
}
