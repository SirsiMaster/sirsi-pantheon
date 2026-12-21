package seba

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var errHTMLInstalledCleanup = errors.New("diagram installed but staging cleanup failed")

// writeLocalHTML stages output in a same-directory private workspace. Inherited
// ACLs and the trust of the destination directory still matter.
func writeLocalHTML(outputPath, html string) error {
	return writeLocalHTMLWith(outputPath, html, clearLocalHTMLDirACL, clearLocalHTMLACL, os.Remove)
}

func writeLocalHTMLWith(outputPath, html string, secureDir func(string) error, secureFile func(*os.File) error, remove func(string) error) (result error) {
	dir := filepath.Dir(outputPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	stage, err := os.MkdirTemp(dir, ".seba-stage-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	var f *os.File
	closed, installed := false, false
	defer func() {
		if f != nil && !closed {
			if err := f.Close(); err != nil {
				result = errors.Join(result, fmt.Errorf("close temporary diagram: %w", err))
			}
		}
		if f != nil && !installed {
			if err := remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, fmt.Errorf("remove temporary diagram: %w", err))
			}
		}
		if err := remove(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
			if installed {
				result = errors.Join(result, errHTMLInstalledCleanup, fmt.Errorf("remove staging directory: %w", err))
			} else {
				result = errors.Join(result, fmt.Errorf("remove staging directory: %w", err))
			}
		}
	}()
	// No content file exists before the staging directory is secured.
	if err := secureDir(stage); err != nil {
		return fmt.Errorf("secure staging directory: %w", err)
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return fmt.Errorf("read staging directory: %w", err)
	}
	if len(entries) != 0 {
		return errors.New("staging directory is not empty")
	}
	f, err = os.CreateTemp(stage, "diagram-*.html")
	if err != nil {
		return fmt.Errorf("create temporary diagram: %w", err)
	}
	if err := secureFile(f); err != nil {
		return fmt.Errorf("secure temporary diagram: %w", err)
	}
	if _, err := f.WriteString(html); err != nil {
		return fmt.Errorf("write temporary diagram: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync temporary diagram: %w", err)
	}
	err = f.Close()
	closed = true
	if err != nil {
		return fmt.Errorf("close temporary diagram: %w", err)
	}
	if err := os.Rename(f.Name(), outputPath); err != nil {
		return fmt.Errorf("replace diagram: %w", err)
	}
	installed = true
	return nil
}
