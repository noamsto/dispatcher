package hosts

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// Path is the cache file.
func Path(getenv func(string) string) string {
	return filepath.Join(classes.DataDir(getenv), "host-map.json")
}

// Read loads the cache; a missing file is an os.ErrNotExist error.
func Read(path string) (Map, error) {
	var m Map
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(data, &m)
	return m, err
}

// Write replaces the cache atomically.
func Write(path string, m Map) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return classes.WriteAtomic(path, append(data, '\n'), ".host-map.*")
}
