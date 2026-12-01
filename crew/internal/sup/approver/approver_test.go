package approver

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func testVerifier(t *testing.T) Verifier {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Verifier{Iterations: MinIterations, Salt: bytes.Repeat([]byte{7}, saltSize), Key: pub}
}

func TestFormatParseRoundTrip(t *testing.T) {
	v := testVerifier(t)
	line := Format(v)
	if !strings.HasPrefix(line, "crew-approver v1 pbkdf2-sha256 600000 ") || !strings.HasSuffix(line, "\n") {
		t.Fatalf("Format = %q", line)
	}
	for _, in := range []string{line, strings.TrimSuffix(line, "\n")} {
		got, err := Parse([]byte(in))
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if got.Iterations != v.Iterations || !bytes.Equal(got.Salt, v.Salt) || !bytes.Equal(got.Key, v.Key) {
			t.Fatalf("Parse = %+v, want %+v", got, v)
		}
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	salt := base64.StdEncoding.EncodeToString(make([]byte, 16))
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	good := "crew-approver v1 pbkdf2-sha256 600000 " + salt + " " + key
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	b64of := func(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }
	cases := map[string]string{
		"empty":              "",
		"five fields":        "crew-approver v1 pbkdf2-sha256 600000 " + salt,
		"seven fields":       good + " extra",
		"double space":       strings.Replace(good, " v1", "  v1", 1),
		"trailing space":     good + " ",
		"tab separator":      strings.Replace(good, " v1", "\tv1", 1),
		"two lines":          good + "\n" + good + "\n",
		"crlf":               good + "\r\n",
		"magic":              strings.Replace(good, "crew-approver", "crew-approvex", 1),
		"version":            strings.Replace(good, " v1 ", " v2 ", 1),
		"kdf":                strings.Replace(good, "pbkdf2-sha256", "argon2id", 1),
		"iterations zero":    strings.Replace(good, " 600000 ", " 0 ", 1),
		"iterations neg":     strings.Replace(good, " 600000 ", " -1 ", 1),
		"iterations plus":    strings.Replace(good, " 600000 ", " +600000 ", 1),
		"iterations leading": strings.Replace(good, " 600000 ", " 0600000 ", 1),
		"iterations over":    strings.Replace(good, " 600000 ", " 10000001 ", 1),
		"iterations huge":    strings.Replace(good, " 600000 ", " 99999999999999999999 ", 1),
		"iterations text":    strings.Replace(good, " 600000 ", " many ", 1),
		"salt short":         strings.Replace(good, salt, b64of(15), 1),
		"salt bad b64":       strings.Replace(good, salt, "!!!!", 1),
		"salt unpadded":      strings.Replace(good, salt, strings.TrimRight(salt, "="), 1),
		"salt urlsafe":       strings.Replace(good, salt, strings.Repeat("_", 24), 1),
		"key short":          strings.Replace(good, key, b64of(31), 1),
		"key long":           strings.Replace(good, key, b64of(33), 1),
		"key empty":          strings.TrimSuffix(good, key),
		"key bad b64":        strings.Replace(good, key, "not base64", 1),
	}
	for name, in := range cases {
		if v, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: Parse(%q) = %+v, want error", name, in, v)
		}
	}
	if _, err := Parse([]byte(strings.Replace(good, " 600000 ", " 10000000 ", 1))); err != nil {
		t.Errorf("upper bound itself refused: %v", err)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestLoad(t *testing.T) {
	v := testVerifier(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "approver")
	writeFile(t, good, Format(v), 0o600)

	got, err := Load(good)
	if err != nil || !bytes.Equal(got.Key, v.Key) {
		t.Fatalf("Load = %+v, %v", got, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(link); err != nil || !bytes.Equal(got.Key, v.Key) {
		t.Fatalf("Load(symlink) = %+v, %v", got, err)
	}
	writeFile(t, filepath.Join(dir, "readable"), Format(v), 0o644)
	if _, err := Load(filepath.Join(dir, "readable")); err != nil {
		t.Fatalf("Load(0644): %v", err)
	}
}

func TestLoadRefuses(t *testing.T) {
	v := testVerifier(t)
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }

	writeFile(t, path("group-writable"), Format(v), 0o620)
	writeFile(t, path("other-writable"), Format(v), 0o602)
	writeFile(t, path("oversize"), Format(v)+strings.Repeat("x", maxFileSize), 0o600)
	writeFile(t, path("malformed"), "crew-approver v1\n", 0o600)
	if err := os.Mkdir(path("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path("fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path("group-writable"), path("link-to-bad")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"group-writable", "other-writable", "oversize", "malformed", "dir", "fifo", "link-to-bad"} {
		if got, err := Load(path(name)); err == nil {
			t.Errorf("Load(%s) = %+v, want error", name, got)
		}
	}
	if _, err := Load(path("missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load(missing) = %v, want ErrNotExist", err)
	}
}

func TestLoadRefusesOtherOwner(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("chown to another uid needs root")
	}
	path := filepath.Join(t.TempDir(), "approver")
	writeFile(t, path, Format(testVerifier(t)), 0o600)
	if err := os.Chown(path, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load of a file owned by another uid succeeded")
	}
}

func TestPathUsesLookupHomeNotEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var asked string
	got, err := Path(func(uid string) (*user.User, error) {
		asked = uid
		return &user.User{Uid: uid, HomeDir: home}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".config", "crew", "approver"); got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
	if asked != strconv.Itoa(os.Getuid()) {
		t.Fatalf("lookup asked for uid %q, want %d", asked, os.Getuid())
	}
}

func TestPathRefuses(t *testing.T) {
	cases := map[string]func(string) (*user.User, error){
		"lookup error": func(string) (*user.User, error) { return nil, errors.New("no passwd") },
		"empty home":   func(uid string) (*user.User, error) { return &user.User{Uid: uid}, nil },
		"relative home": func(uid string) (*user.User, error) {
			return &user.User{Uid: uid, HomeDir: "home/me"}, nil
		},
	}
	for name, lookup := range cases {
		if got, err := Path(lookup); err == nil {
			t.Errorf("%s: Path = %q, want error", name, got)
		}
	}
}

func TestFingerprint(t *testing.T) {
	v := testVerifier(t)
	fp := Fingerprint(v.Key)
	if len(fp) != 16 || strings.Trim(fp, "0123456789abcdef") != "" {
		t.Fatalf("Fingerprint = %q, want 16 lowercase hex", fp)
	}
	if fp == Fingerprint(testVerifier(t).Key) {
		t.Fatal("two keys share a fingerprint")
	}
}

func TestDeriveRefusesWeakOrMalformedVerifier(t *testing.T) {
	pass := []byte("correct horse battery staple")
	v := testVerifier(t)
	weak := v
	weak.Iterations = MinIterations - 1
	shortSalt := v
	shortSalt.Salt = v.Salt[:saltSize-1]
	badKey := v
	badKey.Key = v.Key[:31]
	over := v
	over.Iterations = maxIterations + 1
	for name, bad := range map[string]Verifier{"weak": weak, "short salt": shortSalt, "bad key": badKey, "over": over} {
		if priv, err := Derive(pass, bad); err == nil || priv != nil {
			t.Errorf("%s: Derive = %v, %v; want refusal", name, priv, err)
		}
	}
}

func TestDeriveSignVerifyRoundTrip(t *testing.T) {
	salt := bytes.Repeat([]byte{1}, saltSize)
	priv, err := derive([]byte("correct horse battery staple"), salt, 2)
	if err != nil {
		t.Fatal(err)
	}
	again, err := derive([]byte("correct horse battery staple"), salt, 2)
	if err != nil || !priv.Equal(again) {
		t.Fatal("derive is not deterministic")
	}
	other, err := derive([]byte("correct horse battery stapler"), salt, 2)
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, Message("r1", "d1", "allow_once")))
	if !Verify(pub, "r1", "d1", "allow_once", sig) {
		t.Fatal("valid signature refused")
	}

	otherPub := other.Public().(ed25519.PublicKey)
	otherSig := base64.StdEncoding.EncodeToString(ed25519.Sign(other, Message("r1", "d1", "allow_once")))
	refused := map[string]bool{
		"another key":         Verify(otherPub, "r1", "d1", "allow_once", sig),
		"signed by other key": Verify(pub, "r1", "d1", "allow_once", otherSig),
		"another req":         Verify(pub, "r2", "d1", "allow_once", sig),
		"another digest":      Verify(pub, "r1", "d2", "allow_once", sig),
		"another verdict":     Verify(pub, "r1", "d1", "allow_always", sig),
		"garbage base64":      Verify(pub, "r1", "d1", "allow_once", "%%%"),
		"empty signature":     Verify(pub, "r1", "d1", "allow_once", ""),
		"truncated signature": Verify(pub, "r1", "d1", "allow_once", sig[:len(sig)-4]),
		"empty key":           Verify(nil, "r1", "d1", "allow_once", sig),
		"short key":           Verify(pub[:31], "r1", "d1", "allow_once", sig),
	}
	for name, ok := range refused {
		if ok {
			t.Errorf("%s: Verify = true", name)
		}
	}
}

func TestNewRefusesBeforeDeriving(t *testing.T) {
	if _, _, err := New([]byte("fifteen bytes!!"), MinIterations, rand.Reader); err == nil {
		t.Error("New accepted a 15-byte passphrase")
	}
	if _, _, err := New([]byte("sixteen bytes!!!"), MinIterations-1, rand.Reader); err == nil {
		t.Error("New accepted iterations below the minimum")
	}
	if _, _, err := New([]byte("sixteen bytes!!!"), MinIterations, bytes.NewReader(nil)); err == nil {
		t.Error("New accepted an empty random source")
	}
}

// The only test that pays for full-strength derivations.
func TestNewDerive(t *testing.T) {
	pass := []byte("sixteen bytes!!!")
	v, priv, err := New(pass, MinIterations, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if v.Iterations != MinIterations || len(v.Salt) != saltSize || !v.Key.Equal(priv.Public()) {
		t.Fatalf("New = %+v", v)
	}
	parsed, err := Parse([]byte(Format(v)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Derive(pass, parsed)
	if err != nil || !got.Equal(priv) {
		t.Fatalf("Derive = %v, %v", got, err)
	}
	if got, err := Derive([]byte("sixteen bytes!!?"), parsed); !errors.Is(err, ErrWrongPassphrase) || got != nil {
		t.Fatalf("Derive(wrong) = %v, %v; want ErrWrongPassphrase", got, err)
	}
}

func TestWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config", "crew")
	path := filepath.Join(dir, "approver")
	v := testVerifier(t)
	if err := Write(path, v, false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, %v; want 0600", fi.Mode(), err)
	}
	di, err := os.Stat(dir)
	if err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, %v; want 0700", di.Mode(), err)
	}
	if got, err := Load(path); err != nil || !bytes.Equal(got.Key, v.Key) {
		t.Fatalf("Load after Write = %+v, %v", got, err)
	}

	v2 := testVerifier(t)
	if err := Write(path, v2, false); err == nil {
		t.Fatal("Write replaced an existing verifier without force")
	}
	if got, _ := Load(path); !bytes.Equal(got.Key, v.Key) {
		t.Fatal("refused Write changed the file")
	}
	if err := Write(path, v2, true); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(path); err != nil || !bytes.Equal(got.Key, v2.Key) {
		t.Fatalf("Load after forced Write = %+v, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("dir holds %v, %v; want only the verifier", entries, err)
	}
}

func TestWriteParentMayBeGroupReadable(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(parent, "crew", "approver"), testVerifier(t), false); err != nil {
		t.Fatal(err)
	}
}

func TestWriteRefuses(t *testing.T) {
	leaf := filepath.Join(t.TempDir(), "crew")
	if err := os.Mkdir(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(leaf, 0o770); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(leaf, "approver")
	if err := Write(path, testVerifier(t), false); err == nil {
		t.Error("Write into a group-writable dir succeeded")
	}
	if err := os.Chmod(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	bad := testVerifier(t)
	bad.Salt = bad.Salt[:8]
	if err := Write(path, bad, false); err == nil {
		t.Error("Write of a malformed verifier succeeded")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused Write left %s: %v", path, err)
	}
}
