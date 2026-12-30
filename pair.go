package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"
)

// Connecting a phone the user has not connected before.
//
// Phone and computer make six digits from the phone's certificate as each sees it and from a random
// number of each side, and the user compares them. Somebody in between has another certificate, so the
// digits differ. This computer sends a commitment to its number first and the number itself only after
// it knows the phone's, so nobody can try numbers until the digits match.
//
// The digits protect the phone: only the user's tap lets a computer in. This computer is protected by the
// code the user brings from the phone's screen, the beginning of the certificate's fingerprint. Without it,
// anything in the network could pose as the phone and simply say it was allowed.

type pairing struct {
	address     string
	certificate string
	request     string
	digits      string
	client      *http.Client
}

var errRefused = errors.New("refused")

func commitmentTo(nonce []byte) []byte {
	sum := sha256.Sum256(append([]byte("suave-commit-1"), nonce...))
	return sum[:]
}

func digits(certificate, computer, phone []byte) string {
	all := append([]byte("suave-digits-1"), certificate...)
	all = append(all, computer...)
	all = append(all, phone...)
	sum := sha256.Sum256(all)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(sum[:8])%1_000_000)
}

func (p *pairing) step(ctx context.Context, message map[string]string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	text, err := post(ctx, p.client, "https://"+p.address+"/pair", "", message)
	if err != nil {
		return nil, err
	}
	var answer map[string]string
	if err := json.Unmarshal(text, &answer); err != nil {
		return nil, errors.New("the phone's answer could not be read")
	}
	return answer, nil
}

// startPairing gets as far as the six digits.
func startPairing(ctx context.Context, address, code, computer string) (*pairing, error) {
	name, err := os.Hostname()
	if err != nil || name == "" {
		name = "Computer"
	}
	p := &pairing{address: address}
	p.client = client(code, &p.certificate)
	nonce := random(32)
	asked, err := p.step(ctx, map[string]string{
		"step": "ask", "computer": computer, "name": name,
		"commitment": hex.EncodeToString(commitmentTo(nonce)),
	})
	if err != nil {
		return nil, err
	}
	phone, err := hex.DecodeString(asked["nonce"])
	if err != nil || len(phone) != 32 || asked["request"] == "" {
		return nil, errors.New("the phone's answer could not be read")
	}
	p.request = asked["request"]
	// From here on only the very certificate the digits are made from.
	p.client = client(p.certificate, nil)
	certificate, _ := hex.DecodeString(p.certificate)
	p.digits = digits(certificate, nonce, phone)
	_, err = p.step(ctx, map[string]string{
		"step": "open", "request": p.request, "nonce": hex.EncodeToString(nonce),
	})
	return p, err
}

// calledItself is the name a phone gives, without anything that could pose as more than a name.
func calledItself(name string) string {
	kept := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" -_.'", r) {
			return r
		}
		return -1
	}, name)))
	if len(kept) == 0 {
		return "Phone"
	}
	return strings.TrimSpace(string(kept[:min(len(kept), 40)]))
}

// wait returns the connected phone, or nil while the user has not answered within the time.
func (p *pairing) wait(ctx context.Context, patience time.Duration) (*Phone, error) {
	for end := time.Now().Add(patience); ; {
		answer, err := p.step(ctx, map[string]string{"step": "wait", "request": p.request})
		var code status
		switch {
		case errors.As(err, &code) && code == http.StatusServiceUnavailable:
			// Locked for a moment; the request is still there.
		case errors.Is(err, errAway) && ctx.Err() == nil:
			// Android can close the connection of an app the user is not looking at for a moment.
		case err != nil:
			return nil, err
		case answer["state"] == "refused":
			return nil, errRefused
		case answer["state"] == "allowed" && answer["key"] != "":
			return &Phone{
				Name: calledItself(answer["name"]), Since: time.Now(),
				Address: p.address, Certificate: p.certificate, Key: answer["key"],
			}, nil
		}
		if time.Now().After(end) {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
