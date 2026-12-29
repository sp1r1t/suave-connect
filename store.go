package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Kept is what this computer remembers. The key in it opens the phone's setup, so only the user can
// read the file.
type Kept struct {
	// Computer is what this computer calls itself for good.
	Computer string `json:"computer"`
	Phone    *Phone `json:"phone,omitempty"`
}

// Phone is the one this computer was let in by.
type Phone struct {
	Address string `json:"address"`
	// Certificate is the SHA-256 of the certificate the user compared the digits for.
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
	// Tools and Instructions are what the phone offered last, for an assistant that starts while
	// the phone is out of reach.
	Tools        json.RawMessage `json:"tools,omitempty"`
	Instructions string          `json:"instructions,omitempty"`
}

type Store struct {
	path string
	mu   sync.Mutex
	kept Kept
}

func openStore() (*Store, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return openStoreAt(filepath.Join(base, "suave-connect", "phone.json"))
}

func openStoreAt(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &s.kept); err != nil {
			return nil, errors.New(path + " is damaged; delete it and connect the phone again")
		}
	}
	if s.kept.Computer == "" {
		s.kept.Computer = hex.EncodeToString(random(16))
		return s, s.write()
	}
	return s, nil
}

func (s *Store) computer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kept.Computer
}

// phone is a copy, or nil before the first connection.
func (s *Store) phone() *Phone {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept.Phone == nil {
		return nil
	}
	p := *s.kept.Phone
	return &p
}

func (s *Store) setPhone(p Phone) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept.Phone = &p
	return s.write()
}

// change edits the phone with this key; another one that was connected meanwhile stays as it is.
func (s *Store) change(key string, edit func(*Phone)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept.Phone != nil && s.kept.Phone.Key == key {
		edit(s.kept.Phone)
		// What could not be written is learned from the phone again next time.
		_ = s.write()
	}
}

func (s *Store) write() error {
	data, err := json.MarshalIndent(s.kept, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Several assistants can run at once: each writes a file of its own and moves it into place.
	// CreateTemp makes it readable for the user only.
	file, err := os.CreateTemp(dir, "phone-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.path)
}

func random(size int) []byte {
	b := make([]byte, size)
	rand.Read(b) // never fails
	return b
}
