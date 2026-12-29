package main

// Fuzz tests of what suave-connect reads from somebody else: answers in the network, the phone's
// answers, its own file, and what the assistant sends. Nothing here leaves 127.0.0.1.
//
// Run one at a time, for example:
//
//	go test -run '^$' -fuzz FuzzAnnouncement -fuzztime 20m
//
// Without -fuzz, `go test -run Fuzz` runs each once on its starting inputs.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// nowhere is an address on this computer where nothing listens.
const nowhere = "127.0.0.1:1"

func noPhoneFound(context.Context, string) []string { return nil }

// FuzzAnnouncement: any packet that arrives as an answer to the search is read without harm.
func FuzzAnnouncement(f *testing.F) {
	name := dnsmessage.MustNewName("Suave 0123456789abcdef." + service)
	real, _ := (&dnsmessage.Message{
		Header: dnsmessage.Header{Response: true},
		Answers: []dnsmessage.Resource{
			{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(service), Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}, Body: &dnsmessage.PTRResource{PTR: name}},
			{Header: dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypeSRV, Class: dnsmessage.ClassINET}, Body: &dnsmessage.SRVResource{Port: 47392, Target: name}},
			{Header: dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET}, Body: &dnsmessage.TXTResource{TXT: []string{"id=0123456789abcdef"}}},
		},
	}).Pack()
	f.Add(real)
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		found := records{}
		found.read(net.IPv4(127, 0, 0, 1), data)
		found.read(net.IPv4(127, 0, 0, 1), data)
		found.incomplete()
		for _, address := range found.addresses("0123456789abcdef") {
			host, _, err := net.SplitHostPort(address)
			if err != nil || host != "127.0.0.1" {
				t.Fatalf("an address that is not the sender's: %q", address)
			}
		}
		if len(found) > 1 || len(found["127.0.0.1"]) > mostNames {
			t.Fatalf("one sender made %d records", len(found["127.0.0.1"]))
		}
	})
}

// FuzzStoreFile: whatever stands in the key file, the helper says it is damaged or goes on.
func FuzzStoreFile(f *testing.F) {
	f.Add([]byte(`{"computer":"00112233445566778899aabbccddeeff","phone":{"address":"192.168.1.20:47392","certificate":"` + hex.EncodeToString(make([]byte, 32)) + `","key":"k"}}`))
	f.Add([]byte(`{"phone":{"certificate":"abcd"}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "phone.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := openStoreAt(path)
		if err != nil {
			return
		}
		store.computer()
		phone := store.phone()
		if phone == nil {
			return
		}
		// Never the address from the file: the test must not reach into the network.
		store.change(phone.Key, func(kept *Phone) { kept.Address = nowhere })
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ask(ctx, store, noPhoneFound, "tools/list", nil)
		var out bytes.Buffer
		s := newServer(store, &out)
		s.find = noPhoneFound
		s.answer(ctx, request{ID: json.RawMessage(`1`), Method: "initialize"})
		s.answer(ctx, request{ID: json.RawMessage(`2`), Method: "tools/list"})
	})
}

// answering is a phone on this computer that says whatever it is told to.
type answering struct {
	*httptest.Server
	certificate string
	mu          sync.Mutex
	status      int
	body        []byte
}

func newAnswering(t testing.TB) *answering {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Suave"}, NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	p := &answering{certificate: hex.EncodeToString(sum[:]), status: 200}
	p.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		w.WriteHeader(p.status)
		w.Write(p.body)
	}))
	p.Config.ErrorLog = nil
	p.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	p.StartTLS()
	t.Cleanup(p.Close)
	return p
}

// FuzzPhoneAnswer: whatever the phone answers, the helper passes on JSON or an error and goes on.
func FuzzPhoneAnswer(f *testing.F) {
	phone := newAnswering(f)
	f.Add(200, []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"get_board"}],"instructions":"x"}}`))
	f.Add(200, []byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"no"}}`))
	f.Add(401, []byte(``))
	f.Add(200, []byte(`{"result":{"tools":{"deep":[[[[[[]]]]]]}}}`))
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if status < 200 || status > 599 {
			status = 200
		}
		phone.mu.Lock()
		phone.status, phone.body = status, body
		phone.mu.Unlock()
		store, err := openStoreAt(filepath.Join(t.TempDir(), "phone.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.setPhone(Phone{Address: phone.Listener.Addr().String(), Certificate: phone.certificate, Key: "k"}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		s := newServer(store, &out)
		s.find = noPhoneFound
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, r := range []request{
			{ID: json.RawMessage(`1`), Method: "initialize"},
			{ID: json.RawMessage(`2`), Method: "tools/list"},
			{ID: json.RawMessage(`3`), Method: "tools/call", Params: json.RawMessage(`{"name":"get_board","arguments":{}}`)},
		} {
			result, err := s.answer(ctx, r)
			if err != nil {
				continue
			}
			// What goes to the assistant has to be JSON it can read.
			if _, err := json.Marshal(result); err != nil {
				t.Fatalf("%s: an answer that cannot be sent: %v", r.Method, err)
			}
		}
		if kept := store.phone(); kept == nil || kept.Key != "k" || kept.Certificate != phone.certificate {
			t.Fatalf("an answer changed which phone is connected")
		}
	})
}

// FuzzAssistantLine: whatever line the assistant sends, the helper answers with JSON lines.
func FuzzAssistantLine(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_board","arguments":{}}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, line []byte) {
		// The two tools that connect take an address from the assistant; they have a test of
		// their own below, with an address that stays on this computer.
		var asked struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		json.Unmarshal(line, &asked)
		if asked.Params.Name == "connect_phone" || asked.Params.Name == "finish_connecting" {
			return
		}
		store, err := openStoreAt(filepath.Join(t.TempDir(), "phone.json"))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		s := newServer(store, &out)
		s.find = noPhoneFound
		s.serve(bytes.NewReader(append(bytes.ReplaceAll(line, []byte("\n"), []byte(" ")), '\n')))
		for _, answer := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
			if len(answer) > 0 && !json.Valid(answer) {
				t.Fatalf("an answer that is not JSON: %q", answer)
			}
		}
	})
}

// FuzzCode: whatever the assistant gives as the code, nothing is connected and nothing breaks.
func FuzzCode(f *testing.F) {
	f.Add("3f2a-91bc-07de-55a0-c418")
	f.Add("")
	f.Add("3F2A 91BC 07DE 55A0 C418 ")
	f.Fuzz(func(t *testing.T, code string) {
		store, err := openStoreAt(filepath.Join(t.TempDir(), "phone.json"))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		s := newServer(store, &out)
		s.find = noPhoneFound
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s.connect(ctx, nowhere, code)
		s.connect(ctx, "", code)
		if store.phone() != nil {
			t.Fatalf("a phone is connected though nothing answered")
		}
	})
}

// FuzzOtherPhone: whatever address and code the assistant gives while a phone is connected, that
// phone stays. The context is over before anything could be dialled, so nothing leaves.
func FuzzOtherPhone(f *testing.F) {
	f.Add("192.168.1.20:47392", "3f2a-91bc-07de-55a0-c418")
	f.Add("example.org:443", "0000-0000-0000-0000-0000")
	f.Add("[fe80::1]:47392", "")
	f.Add("8.8.8.8:53", "ffff-ffff-ffff-ffff-ffff")
	f.Fuzz(func(t *testing.T, address, code string) {
		store, err := openStoreAt(filepath.Join(t.TempDir(), "phone.json"))
		if err != nil {
			t.Fatal(err)
		}
		certificate := hex.EncodeToString(bytes.Repeat([]byte{0xab}, 32))
		if err := store.setPhone(Phone{Address: nowhere, Certificate: certificate, Key: "k"}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		s := newServer(store, &out)
		s.find = noPhoneFound
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.connect(ctx, address, code)
		s.finish(ctx)
		kept := store.phone()
		if kept == nil || kept.Key != "k" || kept.Certificate != certificate || kept.Address != nowhere {
			t.Fatalf("the connected phone changed: %+v", kept)
		}
	})
}
