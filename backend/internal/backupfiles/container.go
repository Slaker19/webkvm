package backupfiles

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	rootfsPrefix = "backup/container/rootfs"
	// maxIndex bounds the memory of the index.
	maxIndex = 3_000_000
)

type containerTree struct {
	open OpenFunc
	name string
	dirs map[string][]Entry
	// links maps a hard link to the member that holds its contents.
	links map[string]string
}

// rootfsPath returns the path of a member inside the container.
func rootfsPath(member string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(path.Clean("/"+member), "/"), rootfsPrefix)
	if !ok || (rest != "" && rest[0] != '/') {
		return "", false
	}
	return path.Clean("/" + rest), true
}

func indexContainer(ctx context.Context, open OpenFunc, name string) (Tree, error) {
	s, err := openTar(open, name)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	t := &containerTree{open: open, name: name, dirs: map[string][]Entry{}, links: map[string]string{}}
	sizes := map[string]int64{}
	count := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		p, ok := rootfsPath(hdr.Name)
		if !ok {
			continue
		}
		if p == "/" {
			t.dirs["/"] = append([]Entry{}, t.dirs["/"]...)
			continue
		}
		if count++; count > maxIndex {
			return nil, errors.New("this backup has too many files to browse")
		}
		e := Entry{Name: path.Base(p), Size: hdr.Size, Modified: hdr.ModTime.Unix()}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.Type, e.Size = TypeDir, 0
			if t.dirs[p] == nil {
				t.dirs[p] = []Entry{}
			}
		case tar.TypeReg:
			e.Type = TypeFile
			sizes[p] = hdr.Size
		case tar.TypeLink:
			target, ok := rootfsPath(hdr.Linkname)
			if !ok {
				continue
			}
			if of, chained := t.links[target]; chained {
				target = of
			}
			e.Type, e.Size = TypeFile, sizes[target]
			t.links[p] = target
		case tar.TypeSymlink:
			e.Type = TypeLink
		default:
			e.Type = TypeOther
		}
		parent := path.Dir(p)
		t.dirs[parent] = append(t.dirs[parent], e)
	}
	if t.dirs["/"] == nil {
		// Storage-optimised exports and Incus VMs carry a binary image.
		return nil, ErrUnsupported
	}
	for _, list := range t.dirs {
		slices.SortFunc(list, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	}
	return t, nil
}

func (t *containerTree) Close() {}

func (t *containerTree) List(_ context.Context, dir string) ([]Entry, bool, error) {
	dir, err := Clean(dir)
	if err != nil {
		return nil, false, err
	}
	list, ok := t.dirs[dir]
	if !ok {
		return nil, false, ErrNotFound
	}
	if len(list) > MaxEntries {
		return list[:MaxEntries], true, nil
	}
	return list, false, nil
}

func (t *containerTree) lookup(p string) (Entry, bool) {
	for _, e := range t.dirs[path.Dir(p)] {
		if e.Name == path.Base(p) {
			return e, true
		}
	}
	return Entry{}, false
}

func (t *containerTree) Fetch(ctx context.Context, name, dest string) (bool, error) {
	p, err := Clean(name)
	if err != nil {
		return false, err
	}
	if _, isDir := t.dirs[p]; isDir {
		return true, t.fetchDir(ctx, p, dest)
	}
	if e, ok := t.lookup(p); !ok || e.Type != TypeFile {
		return false, ErrNotFound
	}
	if target, linked := t.links[p]; linked {
		p = target
	}
	return false, t.each(ctx, func(member string, hdr *tar.Header, r io.Reader) (bool, error) {
		if member != p || hdr.Typeflag != tar.TypeReg {
			return false, nil
		}
		return true, copySparse(ctx, dest, r)
	})
}

// each walks the container files until fn says it is done.
func (t *containerTree) each(ctx context.Context, fn func(member string, hdr *tar.Header, r io.Reader) (done bool, err error)) error {
	s, err := openTar(t.open, t.name)
	if err != nil {
		return err
	}
	defer s.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := s.Next()
		if errors.Is(err, io.EOF) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		member, ok := rootfsPath(hdr.Name)
		if !ok {
			continue
		}
		if done, err := fn(member, hdr, s); done || err != nil {
			return err
		}
	}
}

// fetchDir writes the directory as a tar with names relative to it.
func (t *containerTree) fetchDir(ctx context.Context, dir, dest string) error {
	inside := func(p string) (string, bool) {
		if dir == "/" {
			return strings.TrimPrefix(p, "/"), p != "/"
		}
		return strings.CutPrefix(p, dir+"/")
	}
	// A hard link to a file outside the directory gets its own contents: they
	// are copied when that file goes by, under the first of such names.
	outside := map[string]string{}
	for link, target := range t.links {
		if _, ok := inside(link); !ok {
			continue
		}
		if _, ok := inside(target); !ok && (outside[target] == "" || link < outside[target]) {
			outside[target] = link
		}
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	var written int64
	put := func(hdr *tar.Header, name string, r io.Reader) error {
		if written += hdr.Size; written >= 64<<20 {
			written = 0
			if err := checkFree(path.Dir(dest), hdr.Size); err != nil {
				return err
			}
		}
		out := *hdr
		out.Name = name
		out.PAXRecords, out.Format = nil, tar.FormatUnknown
		if out.Typeflag == tar.TypeDir {
			out.Name += "/"
		}
		if err := tw.WriteHeader(&out); err != nil {
			return err
		}
		if out.Typeflag == tar.TypeReg {
			_, err := io.Copy(tw, r)
			return err
		}
		return nil
	}
	err = t.each(ctx, func(member string, hdr *tar.Header, r io.Reader) (bool, error) {
		if link := outside[member]; link != "" && hdr.Typeflag == tar.TypeReg {
			name, _ := inside(link)
			return false, put(hdr, name, r)
		}
		name, ok := inside(member)
		if !ok {
			return false, nil
		}
		if hdr.Typeflag != tar.TypeLink {
			return false, put(hdr, name, r)
		}
		target := t.links[member]
		out := *hdr
		if first := outside[target]; first == member {
			return false, nil // already written with its contents
		} else if first != "" {
			target = first
		}
		out.Linkname, ok = inside(target)
		if !ok {
			return false, nil
		}
		return false, put(&out, name, nil)
	})
	if err != nil && !errors.Is(err, ErrNotFound) { // the end of the archive
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return f.Close()
}

// NeedsArchive is true: every file is read from the archive when asked for.
func (t *containerTree) NeedsArchive() bool { return true }
