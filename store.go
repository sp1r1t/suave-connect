package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Kept is what this computer remembers. The key in it opens the phone's setup, so only the user can
// read the file.
type Kept struct {
	// Computer is what this computer calls itself for good.
	Computer string `json:"computer"`
	// Phones are in the order they were connected. What the first one says about itself reaches every
	// assistant; the others are only asked when the assistant names them, see tools.
	Phones []Phone `json:"phones,omitempty"`
}

// Phone is one that let this computer in.
type Phone struct {
	// Name is what the phone calls itself, and different for each.
	Name    string    `json:"name"`
	Since   time.Time `json:"since"`
	Address string    `json:"address"`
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

// read takes over what the file holds; without a file, nothing is known yet. A damaged one says nothing:
// what this program knew before still holds, and one that starts now lets the user connect the phones again.
func (s *Store) read() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.kept.Phones = nil
		return nil
	}
	if err != nil {
		return err
	}
	var kept Kept
	damaged := func(p Phone) bool { return p.Name == "" || !isCertificate(p.Certificate) }
	if json.Unmarshal(data, &kept) == nil && !slices.ContainsFunc(kept.Phones, damaged) {
		s.kept = kept
	}
	return nil
}

func isCertificate(text string) bool {
	data, err := hex.DecodeString(text)
	return err == nil && len(data) == sha256.Size && hex.EncodeToString(data) == text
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
		if time.Now().After(end) {
			return nil, err
		}
		if info, gone := os.Stat(path); gone == nil && time.Since(info.ModTime()) > 3*time.Second {
			os.Remove(path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *Store) computer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kept.Computer
}

// phones are copies, in the order they were connected.
func (s *Store) phones() []Phone {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Unreadable just now, what was known before still holds.
	_ = s.read()
	return slices.Clone(s.kept.Phones)
}

// add keeps the phone that was just connected and returns it with the name it has here. It takes the
// place of itself only: one with another certificate is another phone, whatever it calls itself.
func (s *Store) add(p Phone) (Phone, error) {
	err := s.update(func(kept *Kept) bool {
		for i, known := range kept.Phones {
			if known.Certificate == p.Certificate {
				p.Name = known.Name
				kept.Phones[i] = p
				return true
			}
		}
		p.Name = unlike(kept.Phones, p.Name)
		kept.Phones = append(kept.Phones, p)
		return true
	})
	return p, err
}

// unlike is the name, with a number if a phone has it already.
func unlike(phones []Phone, name string) string {
	for n := 1; ; n++ {
		next := name
		if n > 1 {
			next = fmt.Sprintf("%s (%d)", name, n)
		}
		if !slices.ContainsFunc(phones, func(p Phone) bool { return strings.EqualFold(p.Name, next) }) {
			return next
		}
	}
}

// forget removes the phone with this certificate. Only the user does that.
func (s *Store) forget(certificate string) error {
	return s.update(func(kept *Kept) bool {
		kept.Phones = slices.DeleteFunc(kept.Phones, func(p Phone) bool { return p.Certificate == certificate })
		return true
	})
}

// change edits this phone, unless it was forgotten or connected anew meanwhile.
func (s *Store) change(phone Phone, edit func(*Phone)) {
	// What could not be written is learned from the phone again next time.
	_ = s.update(func(kept *Kept) bool {
		for i := range kept.Phones {
			if p := &kept.Phones[i]; p.Certificate == phone.Certificate && p.Key == phone.Key {
				edit(p)
				return true
			}
		}
		return false
	})
}

func (s *Store) write() error {
	data, err := json.Marshal(s.kept)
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
