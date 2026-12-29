package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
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

// Store is the file this computer remembers in. Several assistants run at once, each with a program of
// its own, so the file is read again before every use and changed only under a lock.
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
	if err := s.read(); err != nil {
		return nil, err
	}
	if s.kept.Computer != "" {
		return s, nil
	}
	return s, s.update(func(*Kept) bool { return true })
}

// read takes over what the file holds; without a file, nothing is known yet.
func (s *Store) read() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.kept.Phone = nil
		return nil
	}
	if err != nil {
		return err
	}
	var kept Kept
	if json.Unmarshal(data, &kept) != nil || kept.Phone != nil && !isCertificate(kept.Phone.Certificate) {
		return errors.New(s.path + " is damaged; delete it and connect the phone again")
	}
	s.kept = kept
	return nil
}

func isCertificate(text string) bool {
	data, err := hex.DecodeString(text)
	return err == nil && len(data) == sha256.Size
}

// update reads the file, lets edit change what it holds, and writes it when edit says so.
func (s *Store) update(edit func(*Kept) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	unlock, err := lock(s.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.read(); err != nil {
		return err
	}
	if !edit(&s.kept) {
		return nil
	}
	if s.kept.Computer == "" {
		s.kept.Computer = hex.EncodeToString(random(16))
	}
	return s.write()
}

// lock waits for a moment until no other program changes the file. A lock somebody left behind by
// ending in the middle does not count for long.
func lock(path string) (func(), error) {
	for end := time.Now().Add(5 * time.Second); ; {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			file.Close()
			return func() { os.Remove(path) }, nil
		}
		if info, gone := os.Stat(path); gone == nil && time.Since(info.ModTime()) > 3*time.Second {
			os.Remove(path)
			continue
		}
		if time.Now().After(end) {
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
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
	// Unreadable just now, what was known before still holds.
	_ = s.read()
	if s.kept.Phone == nil {
		return nil
	}
	p := *s.kept.Phone
	return &p
}

var errPhoneKept = errors.New("another phone is connected")

// setPhone keeps the phone that was just connected. It never takes the place of another one: only
// forget makes room, and that is the user's.
func (s *Store) setPhone(p Phone) error {
	other := false
	err := s.update(func(kept *Kept) bool {
		other = kept.Phone != nil && !strings.EqualFold(kept.Phone.Certificate, p.Certificate)
		if !other {
			kept.Phone = &p
		}
		return !other
	})
	if err == nil && other {
		return errPhoneKept
	}
	return err
}

// forget makes room for another phone; whether there was one.
func (s *Store) forget() (known bool, err error) {
	err = s.update(func(kept *Kept) bool {
		known = kept.Phone != nil
		kept.Phone = nil
		return known
	})
	return known, err
}

// change edits the phone with this key; another one that was connected meanwhile stays as it is.
func (s *Store) change(key string, edit func(*Phone)) {
	// What could not be written is learned from the phone again next time.
	_ = s.update(func(kept *Kept) bool {
		if kept.Phone == nil || kept.Phone.Key != key {
			return false
		}
		edit(kept.Phone)
		return true
	})
}

func (s *Store) write() error {
	data, err := json.MarshalIndent(s.kept, "", "  ")
	if err != nil {
		return err
	}
	// Written beside it and moved into place, so nobody reads half of it. CreateTemp makes it
	// readable for the user only.
	file, err := os.CreateTemp(filepath.Dir(s.path), "phone-*.tmp")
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
