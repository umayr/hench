// Package disk reads and writes the small files hench keeps, and finds their folders.
package disk

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// XDG is the folder an XDG variable names or, without one, fallback in the home folder.
func XDG(variable, fallback string) string {
	if dir := os.Getenv(variable); filepath.IsAbs(dir) {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

// ReadJSON reads a file into value. Its errors name the file.
func ReadJSON(file string, value any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// WriteJSON replaces a file with value, indented for people.
func WriteJSON(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return Replace(file, append(data, '\n'))
}

// Replace renames the new file into place, since others read these as they change.
func Replace(file string, data []byte) error {
	temp := fmt.Sprintf("%s.%d", file, os.Getpid())
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, file)
}

// IsFile says whether there's a regular file, or a link to one.
func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// ExpandHome is the path with a leading ~/ as the home folder.
func ExpandHome(path string) string {
	if rest, found := strings.CutPrefix(path, "~/"); found {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return path
}
