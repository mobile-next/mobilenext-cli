// Package auth logs in to Mobile Next and keeps the resulting token.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

	windows = "windows"

	dirMode  = 0o700
	fileMode = 0o600
)

var (
	// ErrNotLoggedIn means there is no token for the host.
	ErrNotLoggedIn = errors.New("not logged in")

	// ErrKeyringUnchecked comes with a logout that did all it could, on a machine whose
	// keyring did not answer and was not known to hold a token.
	ErrKeyringUnchecked = errors.New("the OS keyring could not be checked")

	errNotDeleted     = errors.New("the OS keyring did not delete the token")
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

// FromEnv returns the token in the environment, if there is one. It needs no Store, so it
// works on a machine without a home directory.
func FromEnv(getenv func(string) string) (Credential, bool) {
	token := getenv(TokenEnv)
	return Credential{Token: token, Source: SourceEnv}, token != ""
}

// Store keeps one token per API host, so a token for one server is never sent to another.
// Each host has its own file, so two processes logging in and out of different hosts cannot
// undo each other.
type Store struct {
	dir string
}

// record is what is on disk for a host.
type record struct {
	// Token is set only when the user asked for a plaintext file.
	Token string `json:"token,omitempty"`
	// Keyring says the OS keyring was given a token. It tells a keyring that fails to answer
	// for a login from a machine that simply has no keyring.
	Keyring bool `json:"keyring,omitempty"`
}

// NewStore returns the store in the CLI's config directory.
func NewStore(getenv func(string) string) (*Store, error) {
	dir, err := ConfigDir(getenv)
	if err != nil {
		return nil, err
	}
	return &Store{dir: filepath.Join(dir, "hosts")}, nil
}

// ConfigDir is the CLI's folder in the user's config directory: $XDG_CONFIG_HOME, else AppData
// on Windows and ~/.config everywhere else.
func ConfigDir(getenv func(string) string) (string, error) {
	configHome := getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		var err error
		if configHome, err = defaultConfigHome(); err != nil {
			return "", err
		}
	}
	return filepath.Join(configHome, "mobilenext"), nil
}

func defaultConfigHome() (string, error) {
	if runtime.GOOS == windows {
		// Windows has no file modes. This folder is private to the user by its own rules.
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("find config directory: %w", err)
		}
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w", err)
	}
	return filepath.Join(home, ".config"), nil
}

// Load returns the token stored for host, or ErrNotLoggedIn.
func (s *Store) Load(host string) (Credential, error) {
	saved, err := s.read(host)
	if err != nil {
		return Credential{}, err
	}
	// The file comes first: a machine that uses it usually has no working keyring.
	if saved.Token != "" {
		return Credential{Token: saved.Token, Source: SourceFile}, nil
	}

	token, err := keyringGet(host)
	switch {
	case err == nil:
		if !saved.Keyring {
			// Noted for logout. Failing to is no reason to refuse the token.
			_ = s.write(host, record{Keyring: true})
		}
		return Credential{Token: token, Source: SourceKeyring}, nil
	case errors.Is(err, keyring.ErrNotFound) || !saved.Keyring:
		return Credential{}, ErrNotLoggedIn
	default:
		return Credential{}, fmt.Errorf("read the OS keyring (set %s, or log in with --insecure-storage): %w", TokenEnv, err)
	}
}

// SaveToKeyring stores the token in the OS keyring and drops any plaintext copy.
func (s *Store) SaveToKeyring(host, token string) error {
	previous, err := s.read(host)
	if err != nil {
		return err
	}
	// Recorded first: a write that times out may still land, and logout has to know.
	if err := s.write(host, record{Token: previous.Token, Keyring: true}); err != nil {
		return err
	}
	if err := keyringSet(host, token); err != nil {
		// After these two the token may be in the keyring all the same.
		if !errors.Is(err, errKeyringTimeout) && !errors.Is(err, errNotStored) {
			err = errors.Join(err, s.write(host, previous))
		}
		return fmt.Errorf("store the token in the OS keyring (without one, use --insecure-storage): %w", err)
	}
	return s.write(host, record{Keyring: true})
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

// SaveToFile stores the token in plaintext and drops any copy in the keyring.
func (s *Store) SaveToFile(host, token string) error {
	saved, err := s.read(host)
	if err != nil {
		return err
	}
	saved.Token = token
	if err := s.write(host, saved); err != nil {
		return err
	}
	// Also without a note of one: this machine may have no keyring, or one from before notes.
	if err := keyringDelete(host); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		// The login itself worked, and the record still says the keyring has a token, so
		// logout will try again.
		return nil
	}
	return s.write(host, record{Token: token})
}

// Tokens returns every token stored for host: a login to a file can leave an older one in a
// keyring that was locked. What cannot be read is left out, and is for Delete to report.
func (s *Store) Tokens(host string) []string {
	tokens := []string{}
	if saved, err := s.read(host); err == nil && saved.Token != "" {
		tokens = append(tokens, saved.Token)
	}
	if token, err := keyringGet(host); err == nil && token != "" && !slices.Contains(tokens, token) {
		tokens = append(tokens, token)
	}
	return tokens
}

// Delete removes the stored token for host, or returns ErrNotLoggedIn when there is none. It
// fails when the keyring is known to hold a token that could not be deleted.
func (s *Store) Delete(host string) error {
	saved, err := s.read(host)
	if err != nil {
		return err
	}

	keyringErr := keyringDelete(host)
	// A token is there when a login was noted, or when the keyring was just seen to keep it.
	known := saved.Keyring || errors.Is(keyringErr, errNotDeleted)
	if keyringErr != nil && !errors.Is(keyringErr, keyring.ErrNotFound) && known {
		return errors.Join(
			fmt.Errorf("a token is still in the OS keyring; unlock it and log out again: %w", keyringErr),
			s.write(host, record{Keyring: true}),
		)
	}
	if err := os.Remove(s.path(host)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete credentials: %w", err)
	}
	var result error
	if saved.Token == "" && keyringErr != nil {
		result = ErrNotLoggedIn
	}
	if isInconclusive(keyringErr) {
		return errors.Join(result, fmt.Errorf("%w: %w", ErrKeyringUnchecked, keyringErr))
	}
	return result
}

// isInconclusive reports whether a failed delete leaves open if the keyring has a token.
func isInconclusive(err error) bool {
	return err != nil && !errors.Is(err, keyring.ErrNotFound) && !errors.Is(err, keyring.ErrUnsupportedPlatform)
}

func (s *Store) path(host string) string {
	// A host can hold a port, and Windows does not allow ":" in a filename.
	return filepath.Join(s.dir, url.QueryEscape(host)+".json")
}

func (s *Store) read(host string) (record, error) {
	saved := record{}
	data, err := os.ReadFile(s.path(host))
	if errors.Is(err, fs.ErrNotExist) {
		return saved, nil
	}
	if err != nil {
		return saved, fmt.Errorf("read credentials: %w", err)
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		return saved, fmt.Errorf("read credentials %s: %w", s.path(host), err)
	}
	return saved, nil
}

// write replaces the file in one step, so a crash cannot leave half a token. CreateTemp makes
// the new file private whatever mode the old one had.
func (s *Store) write(host string, saved record) error {
	data, err := json.Marshal(saved)
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	if err := os.MkdirAll(s.dir, dirMode); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	temp, err := os.CreateTemp(s.dir, "new-*")
	if err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	_, writeErr := temp.Write(data)
	if err := errors.Join(writeErr, temp.Chmod(fileMode), temp.Close()); err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	if err := os.Rename(temp.Name(), s.path(host)); err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}
	return nil
}

func keyringGet(host string) (string, error) {
	var token string
	err := withKeyringTimeout(func() error {
		found, err := keyring.Get(keyringService, host)
		token = found
		return err //nolint:wrapcheck // Wrapped by the callers.
	})
	if err != nil {
		// token may still be written to after a timeout.
		return "", err
	}
	return token, nil
}

func keyringSet(host, token string) error {
	return withKeyringTimeout(func() error {
		if err := keyring.Set(keyringService, host, token); err != nil {
			return err //nolint:wrapcheck // Wrapped by the callers.
		}
		return verifyStored(token, func() (string, error) { return keyring.Get(keyringService, host) })
	})
}

// keyringDelete looks afterwards: on Linux a person can dismiss the question that a keyring
// asks before it deletes, and the library reports that as done.
func keyringDelete(host string) error {
	return withKeyringTimeout(func() error {
		if err := keyring.Delete(keyringService, host); err != nil {
			return err //nolint:wrapcheck // Wrapped by the callers.
		}
		return verifyDeleted(func() (string, error) { return keyring.Get(keyringService, host) })
	})
}

func verifyDeleted(read func() (string, error)) error {
	_, err := read()
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errNotDeleted, err)
	}
	return errNotDeleted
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
