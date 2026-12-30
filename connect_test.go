package main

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
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakePhone answers as Suave does.
type fakePhone struct {
	*httptest.Server
	certificate []byte

	mu     sync.Mutex
	open   bool
	answer string // "", "allowed" or "refused"
	key    string
	name   string
	locked bool
	newer  bool // offers one more tool
	digits string
	calls  []string
	commit string
	nonce  []byte
	// Unless status is 0, it says this whatever it is asked.
	status int
	body   []byte
}

func newPhone(t testing.TB) *fakePhone {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Suave"}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	p := &fakePhone{certificate: sum[:], open: true, key: "the-key", name: "Serenity 8", nonce: bytes.Repeat([]byte{9}, 32)}
	p.Server = httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	p.Config.ErrorLog = nil
	p.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	p.StartTLS()
	t.Cleanup(p.Close)
	return p
}

func (p *fakePhone) address() string { return p.Listener.Addr().String() }

func (p *fakePhone) code() string { return hex.EncodeToString(p.certificate)[:codeLength] }

func (p *fakePhone) sentence() map[string]any {
	c := p.code()
	return map[string]any{"address": p.address(), "code": strings.ToUpper(c[:4]) + "-" + c[4:]}
}

func (p *fakePhone) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != 0 {
		w.WriteHeader(p.status)
		w.Write(p.body)
		return
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	if r.URL.Path == "/pair" {
		var m map[string]string
		json.NewDecoder(r.Body).Decode(&m)
		switch m["step"] {
		case "ask":
			if !p.open {
				w.WriteHeader(403)
				return
			}
			p.commit = m["commitment"]
			reply(map[string]string{"request": "r", "nonce": hex.EncodeToString(p.nonce)})
		case "open":
			nonce, _ := hex.DecodeString(m["nonce"])
			if hex.EncodeToString(commitmentTo(nonce)) != p.commit {
				w.WriteHeader(403)
				return
			}
			p.digits = digits(p.certificate, nonce, p.nonce)
			reply(map[string]string{"state": "waiting"})
		case "wait":
			switch p.answer {
			case "":
				reply(map[string]string{"state": "waiting"})
			case "allowed":
				reply(map[string]string{"state": "allowed", "key": p.key, "name": p.name})
			default:
				reply(map[string]string{"state": p.answer})
			}
		}
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+p.key {
		w.WriteHeader(401)
		return
	}
	if p.locked {
		w.WriteHeader(503)
		return
	}
	var m struct {
		Method string
		Params struct {
			Name      string
			Arguments json.RawMessage
		}
	}
	json.NewDecoder(r.Body).Decode(&m)
	result := map[string]any{}
	switch m.Method {
	case "initialize":
		result["instructions"] = "About this keyboard"
	case "tools/list":
		p.calls = append(p.calls, "list")
		result["tools"] = []any{
			map[string]any{"name": "get_board"}, map[string]any{"name": "connect_phone", "title": "Mine"}, "no tool",
		}
		if p.newer {
			result["tools"] = []any{map[string]any{"name": "get_board"}, map[string]any{"name": "new_tool"}}
		}
	case "tools/call":
		p.calls = append(p.calls, m.Params.Name+string(m.Params.Arguments))
		result["content"] = []any{map[string]any{"type": "text", "text": "the Board"}}
	}
	reply(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
}

func (p *fakePhone) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

// assistant drives the server as Claude Code does.
type assistant struct {
	t    *testing.T
	in   io.Writer
	out  chan map[string]any
	next int
}

func start(t *testing.T, store *Store, find finder) (*assistant, *server) {
	t.Helper()
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	s := newServer(store, outWrite)
	s.find = find
	s.patience = 0
	go s.serve(inRead)
	t.Cleanup(func() { inWrite.Close() })
	a := &assistant{t: t, in: inWrite, out: make(chan map[string]any, 10)}
	go func() {
		d := json.NewDecoder(outRead)
		for {
			var m map[string]any
			if d.Decode(&m) != nil {
				return
			}
			a.out <- m
		}
	}()
	return a, s
}

func (a *assistant) receive() map[string]any {
	a.t.Helper()
	select {
	case m := <-a.out:
		return m
	case <-time.After(10 * time.Second):
		a.t.Fatal("no answer")
		return nil
	}
}

func (a *assistant) ask(method string, params any) map[string]any {
	a.t.Helper()
	a.next++
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": a.next, "method": method, "params": params})
	a.in.Write(append(data, '\n'))
	return a.receive()
}

func (a *assistant) tool(name string, arguments any) (string, bool) {
	a.t.Helper()
	m := a.ask("tools/call", map[string]any{"name": name, "arguments": arguments})
	if m["method"] == "notifications/tools/list_changed" {
		m = a.receive()
	}
	return a.text(m)
}

func (a *assistant) text(m map[string]any) (string, bool) {
	a.t.Helper()
	result, ok := m["result"].(map[string]any)
	if !ok {
		a.t.Fatalf("no result: %v", m)
	}
	failed, _ := result["isError"].(bool)
	return result["content"].([]any)[0].(map[string]any)["text"].(string), failed
}

func names(m map[string]any) string {
	var all []string
	for _, tool := range m["result"].(map[string]any)["tools"].([]any) {
		all = append(all, tool.(map[string]any)["name"].(string))
	}
	return strings.Join(all, " ")
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := openStoreAt(filepath.Join(t.TempDir(), "c", "phone.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// one is the phone that was connected first, or nil.
func one(s *Store) *Phone {
	if phones := s.phones(); len(phones) > 0 {
		return &phones[0]
	}
	return nil
}

func nobody(context.Context, string) string { return "" }

// at is a network in which these addresses claim to be the phone.
func at(addresses ...string) finder {
	return func(ctx context.Context, certificate string) string {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		claims := make(chan string, len(addresses))
		for _, a := range addresses {
			claims <- a
		}
		return firstThatIs(ctx, certificate, claims)
	}
}

func contains(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q does not say %q", text, part)
	}
}

func connected(t *testing.T, p *fakePhone, find finder) (*assistant, *Store) {
	t.Helper()
	store := newStore(t)
	a, _ := start(t, store, find)
	if text, failed := a.tool("connect_phone", p.sentence()); failed {
		t.Fatal(text)
	}
	p.set(func() { p.answer = "allowed" })
	if text, failed := a.tool("finish_connecting", map[string]any{}); failed {
		t.Fatal(text)
	}
	return a, store
}

func TestDigitsAreTheOnesThePhoneMakes(t *testing.T) {
	// The same values are checked in Suave.
	certificate := make([]byte, 32)
	for i := range certificate {
		certificate[i] = byte(i)
	}
	if d := digits(certificate, bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, 32)); d != "574904" {
		t.Fatal(d)
	}
}

func TestConnectingAPhone(t *testing.T) {
	p := newPhone(t)
	store := newStore(t)
	a, _ := start(t, store, nobody)

	hello := a.ask("initialize", map[string]any{"protocolVersion": "2025-06-18"})["result"].(map[string]any)
	if hello["protocolVersion"] != "2025-06-18" {
		t.Fatal(hello)
	}
	if got := names(a.ask("tools/list", nil)); got != "connect_phone finish_connecting" {
		t.Fatal(got)
	}
	text, _ := a.tool("get_board", nil)
	contains(t, text, "connect_phone")

	text, _ = a.tool("connect_phone", p.sentence())
	contains(t, text, p.digits[:3]+" "+p.digits[3:])
	text, _ = a.tool("finish_connecting", nil)
	contains(t, text, "not answered")
	p.set(func() { p.answer = "allowed" })
	m := a.ask("tools/call", map[string]any{"name": "finish_connecting"})
	if m["method"] != "notifications/tools/list_changed" {
		t.Fatal(m)
	}
	text, _ = a.text(a.receive())
	contains(t, text, "About this keyboard")
	if got := names(a.ask("tools/list", nil)); got != "connect_phone finish_connecting get_board" {
		t.Fatal(got)
	}
	text, failed := a.tool("get_board", map[string]any{"id": "x"})
	if text != "the Board" || failed || !slices.Contains(p.calls, `get_board{"id":"x"}`) {
		t.Fatal(text, p.calls)
	}
	if info, err := os.Stat(store.path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatal(info.Mode(), err)
	}
	again, err := openStoreAt(store.path)
	if err != nil || one(again).Key != p.key || again.computer() != store.computer() {
		t.Fatal("not kept", err)
	}
}

func TestSomebodyInBetweenShowsOtherDigits(t *testing.T) {
	phone, other := newPhone(t), newPhone(t)
	seen := ""
	for _, p := range []*fakePhone{phone, other} {
		started, err := startPairing(context.Background(), p.address(), p.code(), "ab")
		if err != nil {
			t.Fatal(err)
		}
		if started.digits != p.digits || started.digits == seen {
			t.Fatal(started.digits, p.digits, seen)
		}
		seen = started.digits
	}
}

func TestSomethingThatPosesAsThePhone(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	// It would let anybody in at once, without the user having seen anything.
	other.answer = "allowed"
	store := newStore(t)
	a, _ := start(t, store, at(other.address()))
	for how, says := range map[string]string{other.address(): "not the phone", "": "not found"} {
		text, failed := a.tool("connect_phone", map[string]any{"address": how, "code": p.code()})
		contains(t, text, says)
		if !failed || other.digits != "" {
			t.Fatal("it was asked")
		}
	}
	for _, code := range []string{"", "3f2a", p.code()[:18], p.code() + "00", "zzzz-zzzz-zzzz-zzzz-zzzz"} {
		text, _ := a.tool("connect_phone", map[string]any{"address": other.address(), "code": code})
		contains(t, text, "five groups")
	}
	if _, failed := a.tool("finish_connecting", nil); !failed || one(store) != nil {
		t.Fatal("connected to something else")
	}
}

func TestThePhoneIsFoundByItsCode(t *testing.T) {
	p := newPhone(t)
	a, _ := start(t, newStore(t), at(p.address()))
	text, failed := a.tool("connect_phone", map[string]any{"code": p.code()})
	if failed {
		t.Fatal(text)
	}
	contains(t, text, p.digits[:3])
}

func TestRefusedOrNotExpected(t *testing.T) {
	p := newPhone(t)
	p.open = false
	store := newStore(t)
	a, _ := start(t, store, nobody)
	text, failed := a.tool("connect_phone", p.sentence())
	contains(t, text, "Add a computer")
	p.set(func() { p.open = true; p.answer = "refused" })
	a.tool("connect_phone", p.sentence())
	text, failed = a.tool("finish_connecting", nil)
	contains(t, text, "refused")
	if !failed || one(store) != nil {
		t.Fatal("connected although refused")
	}
}

func TestAPhoneThatMovedIsFoundAgain(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, store := connected(t, p, at(other.address(), p.address()))
	store.change(*one(store), func(kept *Phone) { kept.Address = other.address() })
	if text, _ := a.tool("get_board", nil); text != "the Board" {
		t.Fatal(text)
	}
	if one(store).Address != p.address() {
		t.Fatal("the address was not kept")
	}
	if len(other.calls) != 0 {
		t.Fatal("another device was asked")
	}
}

func TestTheKeyNeverGoesToAnotherDevice(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, store := connected(t, p, nobody)
	store.change(*one(store), func(kept *Phone) { kept.Address = other.address() })
	text, failed := a.tool("get_board", nil)
	contains(t, text, "Another device")
	if !failed || len(other.calls) != 0 {
		t.Fatal("another device was asked")
	}
}

func TestLockedRemovedAndAway(t *testing.T) {
	p := newPhone(t)
	a, store := connected(t, p, nobody)
	p.set(func() { p.locked = true })
	text, _ := a.tool("get_board", nil)
	contains(t, text, "locked")
	p.set(func() { p.locked = false; p.key = "another" })
	text, _ = a.tool("get_board", nil)
	contains(t, text, "does not know this computer")
	p.Close()
	text, _ = a.tool("get_board", nil)
	contains(t, text, "Home network")

	// An assistant that starts now still learns what Suave can do.
	later, _ := start(t, store, nobody)
	hello := later.ask("initialize", map[string]any{})["result"].(map[string]any)
	contains(t, hello["instructions"].(string), "About this keyboard")
	if got := names(later.ask("tools/list", nil)); got != "connect_phone finish_connecting get_board" {
		t.Fatal(got)
	}
}

func TestWhatIsNotARequest(t *testing.T) {
	a, _ := start(t, newStore(t), nobody)
	io.WriteString(a.in, "nonsense\n")
	if m := a.receive(); m["error"].(map[string]any)["code"] != -32700.0 {
		t.Fatal(m)
	}
	io.WriteString(a.in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if m := a.ask("resources/list", nil); m["error"].(map[string]any)["code"] != -32601.0 {
		t.Fatal(m)
	}
}

// connectToo connects one more phone.
func (a *assistant) connectToo(p *fakePhone) string {
	a.t.Helper()
	if text, failed := a.tool("connect_phone", p.sentence()); failed {
		a.t.Fatal(text)
	}
	p.set(func() { p.answer = "allowed" })
	text, failed := a.tool("finish_connecting", nil)
	if failed {
		a.t.Fatal(text)
	}
	return text
}

func (p *fakePhone) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(p.calls), func(c string) bool { return c == "list" })
}

func TestSeveralPhones(t *testing.T) {
	p, tablet := newPhone(t), newPhone(t)
	tablet.name, tablet.key = "Tablet", "tablet-key"
	a, store := connected(t, p, nobody)
	contains(t, a.connectToo(tablet), "Serenity 8, Tablet")

	// The assistant has to say which one, and only that one is asked, without its name.
	for _, arguments := range []any{nil, map[string]any{"id": "x"}, map[string]any{"phone": "Other"}, map[string]any{"phone": 3}} {
		text, failed := a.tool("get_board", arguments)
		contains(t, text, "Serenity 8, Tablet")
		if !failed {
			t.Fatal(arguments)
		}
	}
	if len(p.asked())+len(tablet.asked()) != 0 {
		t.Fatal("a phone was asked that was not named")
	}
	a.tool("get_board", map[string]any{"id": "x", "phone": "tablet"})
	if got := tablet.asked(); len(p.asked()) != 0 || !slices.Equal(got, []string{`get_board{"id":"x"}`}) {
		t.Fatal(got)
	}
	a.tool("get_board", map[string]any{"phone": "Serenity 8"})
	if len(p.asked()) != 1 || len(tablet.asked()) != 1 {
		t.Fatal("the wrong phone was asked")
	}
	for _, listed := range a.ask("tools/list", nil)["result"].(map[string]any)["tools"].([]any)[2:] {
		schema := listed.(map[string]any)["inputSchema"].(map[string]any)
		phone := schema["properties"].(map[string]any)["phone"].(map[string]any)
		if len(phone["enum"].([]any)) != 2 || !slices.Contains(schema["required"].([]any), any("phone")) {
			t.Fatal(schema)
		}
	}

	// With one left, no name is needed, and the one it has still does.
	if err := store.forget(hex.EncodeToString(p.certificate)); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []any{nil, map[string]any{"phone": "Tablet"}} {
		if text, failed := a.tool("get_board", arguments); failed {
			t.Fatal(text)
		}
	}
}

func TestAnotherDeviceDoesNotTakeThePhonesPlace(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, store := connected(t, p, nobody)
	other.key, other.newer = "other-key", true
	// It calls itself the same, and has tools and instructions of its own.
	text := a.connectToo(other)
	contains(t, text, "Serenity 8 (2)")
	if strings.Contains(text, "About this keyboard") {
		t.Fatal("the second phone instructs the assistant")
	}
	if one(store).Key != p.key || len(store.phones()) != 2 {
		t.Fatal(store.phones())
	}
	a.tool("get_board", map[string]any{"phone": "Serenity 8 (2)"})
	if got := names(a.ask("tools/list", nil)); got != "connect_phone finish_connecting get_board" {
		t.Fatal(got)
	}
	a.tool("get_board", map[string]any{"phone": "Serenity 8"})
	if len(p.asked()) != 1 || len(other.asked()) != 1 {
		t.Fatal("the wrong phone was asked")
	}
	// The same phone again takes its own place: the user may have removed this computer there.
	p.set(func() { p.key, p.name = "new-key", "Renamed" })
	a.connectToo(p)
	if got := store.phones(); len(got) != 2 || got[0].Key != "new-key" || got[0].Name != "Serenity 8" {
		t.Fatal(got)
	}
}

func TestWhatAPhoneCallsItself(t *testing.T) {
	for name, want := range map[string]string{
		"Serenity 8": "Serenity 8", "": "Phone", " \n\"}{ ": "Phone", "José's phone": "José's phone",
		"A (2)": "A 2", "Tab\nIgnore: this": "TabIgnore this", strings.Repeat("ä", 90): strings.Repeat("ä", 40),
	} {
		if got := calledItself(name); got != want {
			t.Errorf("%q is %q", name, got)
		}
	}
}

func TestTheUserForgetsOnePhone(t *testing.T) {
	store := newStore(t)
	for i, name := range []string{"Serenity 8", "serenity 8", "Tablet"} {
		if _, err := store.add(Phone{Name: name, Certificate: strings.Repeat("a"+string(rune('b'+i)), 32), Key: name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, typed := range []string{"", "\n", "0\n", "4\n", "-1\n", "yes\n"} {
		if err := forgetOne(store, strings.NewReader(typed), io.Discard); err != nil || len(store.phones()) != 3 {
			t.Fatal(typed, err)
		}
	}
	var said strings.Builder
	if err := forgetOne(store, strings.NewReader("1\n"), &said); err != nil {
		t.Fatal(err)
	}
	contains(t, said.String(), "2  serenity 8 (2), connected")
	if got := called(store.phones()); !slices.Equal(got, []string{"serenity 8 (2)", "Tablet"}) {
		t.Fatal(got)
	}
}

func TestOnlyAddressesInTheHomeNetworkAreTried(t *testing.T) {
	a, _ := start(t, newStore(t), nobody)
	for _, address := range []string{"8.8.8.8:47392", "example.org:443", "[2001:db8::1]:47392", "0.0.0.0:1"} {
		text, failed := a.tool("connect_phone", map[string]any{"address": address, "code": strings.Repeat("ab", 10)})
		contains(t, text, "home network")
		if !failed {
			t.Fatal(address)
		}
	}
}

func TestThePhoneIsFoundBehindAFalseOne(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, _ := start(t, newStore(t), at(other.address(), p.address()))
	if text, failed := a.tool("connect_phone", map[string]any{"code": p.code()}); failed {
		t.Fatal(text)
	}
}

func TestSeveralProgramsKeepOneFile(t *testing.T) {
	older := newStore(t)
	kept := Phone{Name: "Mine", Address: "192.168.1.2:1", Certificate: strings.Repeat("ab", 32), Key: "old"}
	older.add(kept)
	newer, err := openStoreAt(older.path)
	if err != nil {
		t.Fatal(err)
	}
	kept.Key = "new"
	newer.add(kept)
	older.change(Phone{Certificate: kept.Certificate, Key: "old"}, func(p *Phone) { p.Address = "192.168.1.3:1" })
	if p := one(older); p.Key != "new" || p.Address != "192.168.1.2:1" {
		t.Fatal(p)
	}
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() {
			s, err := openStoreAt(older.path)
			if err != nil {
				t.Error(err)
				return
			}
			s.change(kept, func(p *Phone) { p.Instructions += string(rune('a' + i)) })
		})
	}
	all.Wait()
	if got := one(older).Instructions; len(got) != 20 {
		t.Fatal(got)
	}
}

func TestADamagedFileKeepsNobodyOut(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	for _, text := range []string{"{", `{"computer":"x","phones":[{"name":"a","certificate":"abcd","key":"k"}]}`} {
		// A program that runs still knows its phone.
		a, store := connected(t, p, nobody)
		os.WriteFile(store.path, []byte(text), 0o600)
		if said, failed := a.tool("connect_phone", other.sentence()); failed || one(store).Key != p.key {
			t.Fatal(said)
		}
		// One that starts now lets the user connect the phone again.
		os.WriteFile(store.path, []byte(text), 0o600)
		later, err := openStoreAt(store.path)
		if err != nil || one(later) != nil {
			t.Fatal(err)
		}
	}
}

func TestForgottenWhileThePhoneIsAsked(t *testing.T) {
	p := newPhone(t)
	_, store := connected(t, p, nobody)
	s := newServer(store, io.Discard)
	s.find = nobody
	p.mu.Lock()
	var work sync.WaitGroup
	work.Go(func() { s.learn(context.Background(), *one(store)) })
	time.Sleep(100 * time.Millisecond)
	if err := store.forget(one(store).Certificate); err != nil {
		t.Fatal(err)
	}
	p.mu.Unlock()
	work.Wait()
	if one(store) != nil {
		t.Fatal("the phone came back")
	}
}

func TestADeepAnswerDoesNotGrowTheFile(t *testing.T) {
	p := newPhone(t)
	_, store := connected(t, p, nobody)
	deep := strings.Repeat("[", 5000) + strings.Repeat("0,", 10000) + "0" + strings.Repeat("]", 5000)
	p.set(func() {
		p.status = 200
		p.body = []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"x","y":` + deep + `}]}}`)
	})
	s := newServer(store, io.Discard)
	if _, err := s.learn(context.Background(), *one(store)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(store.path); err != nil || info.Size() > 100_000 {
		t.Fatal(info.Size(), err)
	}
}

func TestALockThatStaysDoesNotHoldForever(t *testing.T) {
	// A folder with something in it cannot be removed as a lock is.
	path := filepath.Join(t.TempDir(), "phone.json.lock")
	os.MkdirAll(filepath.Join(path, "x"), 0o700)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(path, old, old)
	done := make(chan error, 1)
	go func() {
		_, err := lock(path)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("two hold the lock")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("it waits forever")
	}
}

func TestASessionThatStartsLeavesThePhoneAlone(t *testing.T) {
	p := newPhone(t)
	_, store := connected(t, p, nobody)
	p.set(func() { p.calls = nil; p.newer = true })
	a, _ := start(t, store, nobody)
	a.ask("initialize", map[string]any{})
	if got := names(a.ask("tools/list", nil)); got != "connect_phone finish_connecting get_board" {
		t.Fatal(got)
	}
	p.set(func() {
		if len(p.calls) != 0 {
			t.Fatal(p.calls)
		}
	})
	// Once it is used, a newer Suave's tools are learned.
	a.next++
	io.WriteString(a.in, `{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"get_board"}}`+"\n")
	a.receive()
	if m := a.receive(); m["method"] != "notifications/tools/list_changed" {
		t.Fatal(m)
	}
	if got := names(a.ask("tools/list", nil)); got != "connect_phone finish_connecting get_board new_tool" {
		t.Fatal(got)
	}
}

// claim is an answer to the search in which a device says it is the phone with this name.
func claim(t testing.TB, called string, port uint16) []byte {
	t.Helper()
	header := dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(called + "." + service), Class: dnsmessage.ClassINET}
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Answers: []dnsmessage.Resource{
		{Header: header, Body: &dnsmessage.SRVResource{Port: port, Target: header.Name}},
	}}
	data, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWhatIsTakenForAnAnswer(t *testing.T) {
	const id = "0123456789abcdef"
	name := dnsmessage.MustNewName("Suave " + id + "." + service)
	home := net.IPv4(192, 168, 1, 20)
	if got := claimed(home, claim(t, "Suave "+id, 47392), name); got != "192.168.1.20:47392" {
		t.Fatal(got)
	}
	for _, other := range []string{
		claimed(home, []byte("nonsense"), name),
		claimed(home, claim(t, "Suave ffffffffffffffff", 47392), name),
		claimed(home, claim(t, "Suave "+id, 0), name),
		// What comes from outside the home network is not listened to.
		claimed(net.IPv4(8, 8, 8, 8), claim(t, "Suave "+id, 443), name),
	} {
		if other != "" {
			t.Fatal(other)
		}
	}
}

func TestFalseAddressesDoNotHoldUpTheSearch(t *testing.T) {
	p := newPhone(t)
	// They take the connection and never say a word.
	silent := make([]string, 0, 41)
	for range 40 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		silent = append(silent, l.Addr().String())
	}
	began := time.Now()
	if got := at(append(silent, p.address())...)(context.Background(), p.code()); got != p.address() {
		t.Fatal(got)
	}
	if took := time.Since(began); took > time.Second {
		t.Fatal(took)
	}
	// Nor does it go on for longer than it may.
	if got := at(silent...)(context.Background(), p.code()); got != "" || time.Since(began) > 4*time.Second {
		t.Fatal(got, time.Since(began))
	}
}

func TestAPhoneConnectedMeanwhileStays(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	store := newStore(t)
	a, _ := start(t, store, nobody)
	if text, failed := a.tool("connect_phone", other.sentence()); failed {
		t.Fatal(text)
	}
	// Another session of the assistant connects the user's phone.
	session, err := openStoreAt(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.add(Phone{Name: "Mine", Address: p.address(), Certificate: hex.EncodeToString(p.certificate), Key: p.key}); err != nil {
		t.Fatal(err)
	}
	other.set(func() { other.answer, other.key = "allowed", "other-key" })
	if text, failed := a.tool("finish_connecting", nil); failed {
		t.Fatal(text)
	}
	if got := called(session.phones()); !slices.Equal(got, []string{"Mine", "Serenity 8"}) {
		t.Fatal(got)
	}
}
