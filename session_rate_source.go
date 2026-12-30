package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Set once at startup. This is an opaque grouping hint for authenticated
// clients, never a credential. Missing private storage disables the hint.
var sessionRateSource string

func loadSessionRateSource(dir, host, port, database string) (string, error) {
	const size = 32
	path := filepath.Join(dir, "session-rate-source.v1")
	read := func() ([]byte, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != size {
			return nil, errors.New("invalid source file")
		}
		return os.ReadFile(path)
	}
	seed, err := read()
	if errors.Is(err, os.ErrNotExist) {
		f, e := os.CreateTemp(dir, ".session-rate-*")
		if e != nil {
			return "", e
		}
		defer os.Remove(f.Name())
		_, e = io.CopyN(f, rand.Reader, size)
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil {
			return "", e
		}
		if closeErr != nil {
			return "", closeErr
		}
		// Atomic create-if-absent, including concurrent container starts.
		if e = os.Link(f.Name(), path); e != nil && !errors.Is(e, os.ErrExist) {
			return "", e
		}
		seed, err = read()
	}
	if err != nil {
		return "", err
	}
	if len(seed) != size {
		return "", errors.New("invalid source length")
	}
	hash := sha256.New()
	hash.Write(seed)
	hash.Write([]byte("myt-session-rate-v1\x00" + host + "\x00" + port + "\x00" + database))
	return hex.EncodeToString(hash.Sum(nil)), nil
}
