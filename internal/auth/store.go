// Package auth logs in to Mobile Next and keeps the resulting token.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	// TokenEnv overrides the stored token.
	TokenEnv = "MOBILENEXT_TOKEN"

	keyringService = "mobilenext"
	// keyringTimeout bounds a keyring that never answers, such as a locked Secret Service
	// with nothing to prompt for the password.
	keyringTimeout = 10 * time.Second

	dirMode  = 0o700
	fileMode = 0o600
)

var (
	// ErrNotLoggedIn means there is no token for the host.
	ErrNotLoggedIn = errors.New("not logged in")

	errNotStored      = errors.New("the OS keyring accepted the token but did not keep it")
	errKeyringTimeout = errors.New("the OS keyring did not answer; it may be locked")
)

// Source says where a token came from.
type Source string

// The places a token can come from, in the order they are tried.
const (
	SourceEnv     Source = "env"
	SourceFile    Source = "file"
	SourceKeyring Source = "keyring"
)

// Credential is a token and its origin.
type Credential struct {
	Token  string
	Source Source
}

// Store keeps one token per API host, so a token for one server is never sent to another.
// A token is in the OS keyring, or in a 0600 file when the user asked for that.
type Store struct {
	path   string
	getenv func(string) string
}

type credentialsFile struct {
	Hosts map[string]string `json:"hosts"`
}

// NewStore returns the store under the user's config directory: $XDG_CONFIG_HOME, or
// ~/.config on every platform.
func NewStore(getenv func(string) string) (*Store, error) {
	configHome := getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find home directory: %w", err)
		}
		configHome = filepath.Join(home, ".config")
	}
	return &Store{
		path:   filepath.Join(configHome, "mobilenext", "credentials.json"),
		getenv: getenv,
	}, nil
}

// Load returns the token for host, or ErrNotLoggedIn.
func (s *Store) Load(host string) (Credential, error) {
	if token := s.getenv(TokenEnv); token != "" {
		return Credential{Token: token, Source: SourceEnv}, nil
	}

	// The file comes first: a machine that uses it usually has no working keyring.
	file, err := s.readFile()
	if err != nil {
		return Credential{}, err
	}
	if token := file.Hosts[host]; token != "" {
		return Credential{Token: token, Source: SourceFile}, nil
	}

	var token string
	err = withKeyringTimeout(func() error {
		var err error
		token, err = keyring.Get(keyringService, host)
		return err //nolint:wrapcheck // Wrapped below, after the not-found check.
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return Credential{}, ErrNotLoggedIn
	}
	if err != nil {
		return Credential{}, fmt.Errorf("read the OS keyring (set %s, or log in with --insecure-storage): %w", TokenEnv, err)
	}
	return Credential{Token: token, Source: SourceKeyring}, nil
}

// SaveToKeyring stores the token in the OS keyring and drops any plaintext copy.
func (s *Store) SaveToKeyring(host, token string) error {
	err := withKeyringTimeout(func() error {
		if err := keyring.Set(keyringService, host, token); err != nil {
			return err //nolint:wrapcheck // Wrapped below.
		}
		return verifyStored(token, func() (string, error) { return keyring.Get(keyringService, host) })
	})
	if err != nil {
		return fmt.Errorf("store the token in the OS keyring (without one, use --insecure-storage): %w", err)
	}
	_, err = s.removeFromFile(host)
	return err
}

// verifyStored reads a token back, so that a login is only reported when the next command
// will find it.
func verifyStored(token string, read func() (string, error)) error {
	stored, err := read()
	if err != nil {
		return fmt.Errorf("%w: %w", errNotStored, err)
	}
	if stored != token {
		return errNotStored
	}
	return nil
}

// SaveToFile stores the token in plaintext, readable by the user only.
func (s *Store) SaveToFile(host, token string) error {
	file, err := s.readFile()
	if err != nil {
		return err
	}
	file.Hosts[host] = token
	return s.writeFile(file)
}

// Delete removes the stored token for host, or returns ErrNotLoggedIn when there is none.
func (s *Store) Delete(host string) error {
	removed, err := s.removeFromFile(host)
	if err != nil {
		return err
	}

	err = withKeyringTimeout(func() error {
		return keyring.Delete(keyringService, host)
	})
	switch {
	// A machine that keeps its token in the file usually has no keyring to delete from.
	case err == nil || removed:
		return nil
	case errors.Is(err, keyring.ErrNotFound):
		return ErrNotLoggedIn
	default:
		return fmt.Errorf("delete the token from the OS keyring: %w", err)
	}
}

func (s *Store) removeFromFile(host string) (bool, error) {
	file, err := s.readFile()
	if err != nil {
		return false, err
	}
	if _, found := file.Hosts[host]; !found {
		return false, nil
	}
	delete(file.Hosts, host)
	return true, s.writeFile(file)
}

func (s *Store) readFile() (credentialsFile, error) {
	file := credentialsFile{}
	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return file, fmt.Errorf("read credentials: %w", err)
	default:
		if err := json.Unmarshal(data, &file); err != nil {
			return file, fmt.Errorf("read credentials %s: %w", s.path, err)
		}
	}
	if file.Hosts == nil {
		file.Hosts = map[string]string{}
	}
	return file, nil
}

// writeFile replaces the file in one step, so a crash cannot leave half a token. CreateTemp
// makes the new file 0600 whatever mode the old one had.
func (s *Store) writeFile(file credentialsFile) error {
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	temp, err := os.CreateTemp(dir, "credentials-*")
	if err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	_, writeErr := temp.Write(data)
	if err := errors.Join(writeErr, temp.Chmod(fileMode), temp.Close()); err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	if err := os.Rename(temp.Name(), s.path); err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	return nil
}

// withKeyringTimeout gives up on a keyring call that does not return. The channel is
// buffered, so the abandoned goroutine can still finish.
func withKeyringTimeout(call func() error) error {
	done := make(chan error, 1)
	go func() { done <- call() }()

	select {
	case err := <-done:
		return err
	case <-time.After(keyringTimeout):
		return errKeyringTimeout
	}
}
