package sup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
)

// GateCheck pins the gate file a child launch depends on to its expected hash.
type GateCheck struct {
	Path   string
	SHA256 string // lowercase hex
}

// Verify fails unless the file at Path still hashes to SHA256.
func (g GateCheck) Verify() error {
	if g.Path == "" || g.SHA256 == "" {
		return errors.New("gate path and sha256 are both required")
	}
	b, err := os.ReadFile(g.Path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != g.SHA256 {
		return fmt.Errorf("%s hashes to %s, want %s", g.Path, got, g.SHA256)
	}
	return nil
}
