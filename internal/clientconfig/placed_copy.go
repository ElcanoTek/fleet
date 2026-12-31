package clientconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PlacedCopy is a private copy of a bundle that is loaded as if it were in the
// place of the folder it was made from: how `fleet update` asks about a commit
// before the checkout moves to it (ADR-0140). A path that leads into that
// folder reads the copy, and one that leaves the bundle ("../shared") starts
// from the folder's place:
//
//   - every symlink of the copy is replaced by one to where it would lead;
//   - the paths of the manifest that may leave the bundle (plugin_roots,
//     sandbox.containerfile) are taken from there, after ${VAR} substitution,
//     so a variable that names the folder counts too.
//
// Files outside the bundle are only read. A directory there that leads back
// into the folder cannot be made to read the copy: it is a doubt.
type PlacedCopy struct {
	dir    string // the copy, without symlinks
	place  string // the folder it stands for, as configured
	real   string // the same without symlinks
	doubts []string
}

// maxOutsideEntries bounds the look through directories outside the bundle.
const maxOutsideEntries = 20000

var (
	errLeadsBack = errors.New("a path there leads back into it, to the files that are in place now")
	errTooLarge  = errors.New("there are too many files to tell whether one leads back into it")
)

// PlaceCopy makes the copy of a bundle in dir stand in for the folder place. It
// rewrites the symlinks in dir, so it refuses a checkout.
func PlaceCopy(dir, place string) (*PlacedCopy, error) {
	p := &PlacedCopy{}
	var err error
	if p.place, err = filepath.Abs(place); err != nil {
		return nil, err
	}
	if p.real, err = filepath.EvalSymlinks(p.place); err != nil {
		return nil, err
	}
	if p.dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	if p.dir, err = filepath.Abs(p.dir); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(p.dir, ".git")); err == nil || within(p.real, p.dir) || within(p.dir, p.real) {
		return nil, fmt.Errorf("%s is not a private copy of %s", dir, place)
	}
	links := map[string]string{} // all read before the first is replaced
	err = filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		rel, err := filepath.Rel(p.dir, path)
		if err != nil {
			return err
		}
		links[path] = p.follow(filepath.Join(p.real, rel))
		p.doubt(rel, links[path])
		return nil
	})
	if err != nil {
		return nil, err
	}
	for path, target := range links {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := os.Symlink(target, path); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// Load is Load for the copy. doubts says why the answer may be about the folder
// as it is now instead of about the copy; empty when it is not.
func (p *PlacedCopy) Load() (b *Bundle, doubts []string, err error) {
	seen := len(p.doubts)
	b, err = loadBundle(p.dir, p)
	doubts = append([]string(nil), p.doubts...)
	p.doubts = p.doubts[:seen]
	return b, doubts, err
}

// placeManifest points what the manifest names outside the bundle to where it
// is from the folder's place. Without a copy (nil) it changes nothing.
func (p *PlacedCopy) placeManifest(m *manifest, sb *Sandbox) {
	if p == nil {
		return
	}
	for i, r := range m.PluginRoots {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		at := filepath.Clean(r)
		if !filepath.IsAbs(r) {
			at = filepath.Join(p.place, r)
			if within(at, p.place) {
				m.PluginRoots[i] = "." + strings.TrimPrefix(at, p.place) // stays relative
				continue
			}
		}
		m.PluginRoots[i] = p.follow(at)
		p.doubt("plugin_roots: "+r, m.PluginRoots[i])
	}
	if m.Sandbox != nil && strings.TrimSpace(m.Sandbox.Containerfile) != "" {
		at := filepath.Join(p.place, strings.TrimSpace(m.Sandbox.Containerfile))
		if within(at, p.place) {
			sb.ContainerfileAbsPath = p.dir + strings.TrimPrefix(at, p.place)
		} else {
			sb.ContainerfileAbsPath = p.follow(at)
		}
	}
}

// follow returns where path, absolute on this box, leads with the copy in
// place: a path without symlinks, into the copy when it is in the bundle. One
// that leads nowhere is returned as one that leads nowhere.
func (p *PlacedCopy) follow(path string) string {
	cur, rest := "/", strings.Split(path, "/")
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		target, err := os.Readlink(p.at(next))
		if err != nil { // no symlink
			cur = next
			if info, err := os.Stat(p.at(next)); len(rest) > 0 && (err != nil || !info.IsDir()) {
				return p.at(next) + "/."
			}
			continue
		}
		if links++; links > 255 { // a loop
			return p.at(path)
		}
		if filepath.IsAbs(target) {
			cur = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return p.at(cur)
}

// at is where the content of path, which has no symlink in it, is now.
func (p *PlacedCopy) at(path string) string {
	if within(path, p.real) {
		return p.dir + strings.TrimPrefix(path, p.real)
	}
	return path
}

// doubt records a directory outside the bundle that leads back into it.
func (p *PlacedCopy) doubt(what, target string) {
	if within(target, p.dir) {
		return
	}
	queue, seen, entries := []string{target}, map[string]bool{target: true}, 0
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if within(p.real, path) {
				return errLeadsBack
			}
			if entries++; entries > maxOutsideEntries {
				return errTooLarge
			}
			if err != nil || d.Type()&fs.ModeSymlink == 0 {
				return nil //nolint:nilerr // what cannot be read here, the loader cannot read either
			}
			to := p.follow(path)
			if within(to, p.dir) {
				return errLeadsBack
			}
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
			return nil
		})
		if err != nil {
			p.doubts = append(p.doubts, fmt.Errorf("%s leads to %s, outside the bundle, and %w", what, target, err).Error())
			return
		}
	}
}

// within reports whether path is dir or below it; both are clean.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}
