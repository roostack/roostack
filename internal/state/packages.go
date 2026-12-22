package state

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/pkgspec"
)

// The lab keeps the exact package file of every version its services use
// (SPEC.md §8.3.1): generation reads that copy, never the catalog, so a
// restore needs nothing but the backup and a newer catalog never changes a
// running service. The catalog is only what can be installed.

// KeepPackage copies the file for a package version into the lab's state
// as the copy its services use, unless the lab already has that version:
// from the Owner's own packages if one has that name and version, else
// from the catalog. It fails if neither has that version.
func KeepPackage(paths config.Paths, name, version string) error {
	if !pkgspec.ValidName(name) || !pkgspec.ValidVersion(version) {
		return fmt.Errorf("package %q version %q: not a valid package name and version", name, version)
	}
	dst := paths.LabPackageFile(name, version)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	src := filepath.Join(paths.LocalPackageDir(name), version+".yaml")
	if _, err := os.Stat(src); err != nil {
		src = paths.CatalogPackageFile(name, version)
	}
	var data []byte
	var err error
	if name == pkgspec.ExistingName {
		// Built into Roostack, so never from a file of that name.
		src, data = "Roostack's own package "+name, pkgspec.ExistingFile
	} else if data, err = os.ReadFile(src); err != nil {
		return err
	}
	p, err := pkgspec.Parse(data)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	if p.Name != name || p.Version != version {
		return fmt.Errorf("%s is %s %s, not %s %s", src, p.Name, p.Version, name, version)
	}
	// Not secret: 0644, so people can read what runs (SPEC.md §8.3.1).
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFile(dst, data, 0o644)
}

// LoadPackage reads the lab's copy of a package version. A service
// installed before the lab kept copies gets one from the catalog, if the
// catalog still has its version.
func LoadPackage(paths config.Paths, name, version string) (*pkgspec.Package, error) {
	if !pkgspec.ValidName(name) || !pkgspec.ValidVersion(version) {
		return nil, fmt.Errorf("package %q version %q: not a valid package name and version", name, version)
	}
	path := paths.LabPackageFile(name, version)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := KeepPackage(paths, name, version); err != nil {
			return nil, fmt.Errorf("the lab has no copy of %s %s (%s), and it can't be taken from the catalog: %w",
				name, version, path, err)
		}
	}
	p, err := labPackages.load(path)
	if err != nil {
		return nil, err
	}
	if p.Name != name || p.Version != version {
		return nil, fmt.Errorf("%s is %s %s, not %s %s", path, p.Name, p.Version, name, version)
	}
	return p, nil
}

// labPackages keeps the lab's copies of the packages its services use,
// parsed: the checks that run every minute load every service's package,
// and parsing them each time made most of Roostack's garbage.
var labPackages = packageCache{parsed: map[string]cachedPackage{}}

// packageCache keeps packages parsed, each by its file's path and a hash of
// what was in it, and hands out copies.
type packageCache struct {
	mu     sync.Mutex
	parsed map[string]cachedPackage
}

type cachedPackage struct {
	sum [sha256.Size]byte
	p   *pkgspec.Package
}

// load is pkgspec.Load, parsing the file only when what's in it has
// changed. The copy it returns is the caller's to change.
func (c *packageCache) load(path string) (*pkgspec.Package, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		c.mu.Lock()
		delete(c.parsed, path)
		c.mu.Unlock()
		return nil, err
	}
	sum := sha256.Sum256(data)
	c.mu.Lock()
	kept, ok := c.parsed[path]
	c.mu.Unlock()
	if ok && kept.sum == sum {
		return kept.p.Clone(), nil
	}
	p, err := pkgspec.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.mu.Lock()
	c.parsed[path] = cachedPackage{sum: sum, p: p}
	c.mu.Unlock()
	return p.Clone(), nil
}

// PrunePackages deletes the lab's copies of package versions no service
// uses any more. Call it with every service in the lab, after they all
// loaded. keep are more files to keep (a service's previous version while
// it updates).
func PrunePackages(paths config.Paths, services []Service, keep ...string) error {
	used := map[string]bool{}
	for _, k := range keep {
		used[k] = true
	}
	for _, s := range services {
		used[paths.LabPackageFile(s.Instance.Package, s.Instance.Version)] = true
	}
	dirs, err := os.ReadDir(paths.PackagesDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(paths.PackagesDir(), d.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		left := len(files)
		for _, f := range files {
			path := filepath.Join(dir, f.Name())
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".yaml") || used[path] {
				continue
			}
			if err := os.Remove(path); err != nil {
				errs = append(errs, err)
				continue
			}
			left--
		}
		if left == 0 {
			if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// CatalogVersion is the newest version of a package in the catalog, from
// its files' names (<version>.yaml, as in the registry: SPEC.md §8.3.3).
// It returns an error wrapping os.ErrNotExist when the catalog has no such
// package.
func CatalogVersion(paths config.Paths, name string) (string, error) {
	if !pkgspec.ValidName(name) {
		return "", fmt.Errorf("package %q: %w", name, os.ErrNotExist)
	}
	return newestVersion(paths.CatalogPackageDir(name))
}

// newestVersion is the newest <version>.yaml in a package's folder. It
// returns an error wrapping os.ErrNotExist when there's none.
func newestVersion(dir string) (string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	newest := ""
	for _, f := range files {
		version, ok := strings.CutSuffix(f.Name(), ".yaml")
		// registry.yaml is the registry's facts about the package, not a
		// version of it.
		if f.IsDir() || !ok || version == "registry" || !pkgspec.ValidVersion(version) {
			continue
		}
		if newest == "" || pkgspec.CompareVersions(version, newest) > 0 {
			newest = version
		}
	}
	if newest == "" {
		return "", fmt.Errorf("%s has no package file: %w", dir, os.ErrNotExist)
	}
	return newest, nil
}

// LoadCatalogPackage reads the newest version of a package in the catalog:
// what installing it would install.
func LoadCatalogPackage(paths config.Paths, name string) (*pkgspec.Package, error) {
	version, err := CatalogVersion(paths, name)
	if err != nil {
		return nil, err
	}
	path := paths.CatalogPackageFile(name, version)
	p, err := pkgspec.Load(path)
	if err != nil {
		return nil, err
	}
	if p.Name != name || p.Version != version {
		return nil, fmt.Errorf("%s is %s %s, not %s %s", path, p.Name, p.Version, name, version)
	}
	return p, nil
}
