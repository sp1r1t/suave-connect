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
	"strconv"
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
	locked bool
	digits string
	calls  []string
	commit string
	nonce  []byte
}

func newPhone(t *testing.T) *fakePhone {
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
	p := &fakePhone{certificate: sum[:], open: true, key: "the-key", nonce: bytes.Repeat([]byte{9}, 32)}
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
				reply(map[string]string{"state": "allowed", "key": p.key})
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
		result["tools"] = []any{map[string]any{"name": "get_board"}}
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

func nobody(context.Context, string) []string { return nil }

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
	if text != "the Board" || failed || p.calls[0] != `get_board{"id":"x"}` {
		t.Fatal(text, p.calls)
	}
	if info, err := os.Stat(store.path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatal(info.Mode(), err)
	}
	again, err := openStoreAt(store.path)
	if err != nil || again.phone().Key != p.key || again.computer() != store.computer() {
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
	a, _ := start(t, store, func(context.Context, string) []string { return []string{other.address()} })
	for _, how := range []map[string]any{
		{"address": other.address(), "code": p.code()},
		{"code": p.code()},
	} {
		text, failed := a.tool("connect_phone", how)
		contains(t, text, "not the phone")
		if !failed || other.digits != "" {
			t.Fatal("it was asked")
		}
	}
	for _, code := range []string{"", "3f2a", p.code()[:18], p.code() + "00", "zzzz-zzzz-zzzz-zzzz-zzzz"} {
		text, _ := a.tool("connect_phone", map[string]any{"address": other.address(), "code": code})
		contains(t, text, "five groups")
	}
	if _, failed := a.tool("finish_connecting", nil); !failed || store.phone() != nil {
		t.Fatal("connected to something else")
	}
}

func TestThePhoneIsFoundByItsCode(t *testing.T) {
	p := newPhone(t)
	a, _ := start(t, newStore(t), func(_ context.Context, id string) []string {
		if id != p.code()[:idLength] {
			t.Errorf("looked for %q", id)
		}
		return []string{p.address()}
	})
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
	if !failed || store.phone() != nil {
		t.Fatal("connected although refused")
	}
}

func TestAPhoneThatMovedIsFoundAgain(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	find := func(_ context.Context, id string) []string {
		if id != hex.EncodeToString(p.certificate)[:16] {
			t.Errorf("looked for %q", id)
		}
		return []string{other.address(), p.address()}
	}
	a, store := connected(t, p, find)
	store.change(p.key, func(kept *Phone) { kept.Address = other.address() })
	if text, _ := a.tool("get_board", nil); text != "the Board" {
		t.Fatal(text)
	}
	if store.phone().Address != p.address() {
		t.Fatal("the address was not kept")
	}
	if len(other.calls) != 0 {
		t.Fatal("another device was asked")
	}
}

func TestTheKeyNeverGoesToAnotherDevice(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, store := connected(t, p, nobody)
	store.change(p.key, func(kept *Phone) { kept.Address = other.address() })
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

func TestAnswersInTheNetworkAreRead(t *testing.T) {
	name := dnsmessage.MustNewName("Suave 0123456789abcdef._suave._tcp.local.")
	kind := dnsmessage.MustNewName(service)
	header := func(n dnsmessage.Name) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET}
	}
	pack := func(m dnsmessage.Message) []byte {
		m.Response = true
		data, err := m.Pack()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	from := net.IPv4(192, 168, 1, 20)
	r := records{}
	r.read(from, []byte("nonsense"))
	r.read(from, pack(dnsmessage.Message{Answers: []dnsmessage.Resource{
		{Header: header(kind), Body: &dnsmessage.PTRResource{PTR: name}},
		{Header: header(dnsmessage.MustNewName("printer._ipp._tcp.local.")), Body: &dnsmessage.SRVResource{Port: 1, Target: kind}},
	}}))
	if len(r[from.String()]) != 1 || len(r.incomplete()) != 1 || r.addresses("0123456789abcdef") != nil {
		t.Fatal(r)
	}
	r.read(from, pack(dnsmessage.Message{Additionals: []dnsmessage.Resource{
		{Header: header(name), Body: &dnsmessage.SRVResource{Port: 47392, Target: kind}},
		{Header: header(name), Body: &dnsmessage.TXTResource{TXT: []string{"id=0123456789abcdef"}}},
	}}))
	if got := r.addresses("0123456789abcdef"); len(got) != 1 || got[0] != "192.168.1.20:47392" {
		t.Fatal(got)
	}
	if r.addresses("ffffffffffffffff") != nil || len(r.incomplete()) != 0 {
		t.Fatal(r)
	}
}

func TestAnAssistantCannotPutAnotherDeviceInThePhonesPlace(t *testing.T) {
	p, other := newPhone(t), newPhone(t)
	a, store := connected(t, p, nobody)
	other.answer = "allowed"
	other.key = "other-key"
	text, failed := a.tool("connect_phone", other.sentence())
	contains(t, text, "forget")
	if !failed || store.phone().Key != p.key {
		t.Fatal("the phone was replaced")
	}
	// The same phone again is fine: the user may have removed this computer there.
	if text, failed := a.tool("connect_phone", p.sentence()); failed {
		t.Fatal(text)
	}
	if known, err := store.forget(); !known || err != nil {
		t.Fatal(known, err)
	}
	if text, failed := a.tool("connect_phone", other.sentence()); failed {
		t.Fatal(text)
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
	a, _ := start(t, newStore(t), func(context.Context, string) []string {
		return []string{other.address(), p.address()}
	})
	if text, failed := a.tool("connect_phone", map[string]any{"code": p.code()}); failed {
		t.Fatal(text)
	}
}

func TestSeveralProgramsKeepOneFile(t *testing.T) {
	older := newStore(t)
	kept := Phone{Address: "192.168.1.2:1", Certificate: strings.Repeat("ab", 32), Key: "old"}
	older.setPhone(kept)
	newer, err := openStoreAt(older.path)
	if err != nil {
		t.Fatal(err)
	}
	kept.Key = "new"
	newer.setPhone(kept)
	older.change("old", func(p *Phone) { p.Address = "192.168.1.3:1" })
	if p := older.phone(); p.Key != "new" || p.Address != "192.168.1.2:1" {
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
			s.change("new", func(p *Phone) { p.Instructions += string(rune('a' + i)) })
		})
	}
	all.Wait()
	if got := older.phone().Instructions; len(got) != 20 {
		t.Fatal(got)
	}
}

func TestADamagedFileIsNamed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phone.json")
	for _, text := range []string{"{", `{"computer":"x","phone":{"certificate":"abcd","key":"k"}}`} {
		os.WriteFile(path, []byte(text), 0o600)
		if _, err := openStoreAt(path); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Fatal(text, err)
		}
	}
}

func TestASearchDoesNotGrowWithoutEnd(t *testing.T) {
	r := records{}
	for i := range 3000 {
		from := net.IPv4(10, 0, byte(i>>8), byte(i))
		for j := range 20 {
			r.of(from, dnsmessage.MustNewName("x"+strconv.Itoa(j)+"."+service))
		}
	}
	if len(r) != mostSenders || len(r["10.0.0.7"]) != mostNames || len(r.incomplete()) != mostAsked {
		t.Fatal(len(r), len(r["10.0.0.7"]), len(r.incomplete()))
	}
}

// claim is an answer to the search in which a device says it is the phone with this id.
func claim(t *testing.T, called, id string, port uint16) []byte {
	t.Helper()
	header := dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(called + "." + service), Class: dnsmessage.ClassINET}
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Answers: []dnsmessage.Resource{
		{Header: header, Body: &dnsmessage.SRVResource{Port: port, Target: header.Name}},
		{Header: header, Body: &dnsmessage.TXTResource{TXT: []string{"id=" + id}}},
	}}
	data, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAnotherDeviceCannotHideThePhone(t *testing.T) {
	const id = "0123456789abcdef"
	phone, other := net.IPv4(192, 168, 1, 20), net.IPv4(192, 168, 1, 66)
	r := records{}
	for i := range 100 {
		r.read(other, claim(t, "Suave "+strconv.Itoa(i), id, 1))
	}
	r.read(phone, claim(t, "Suave real", id, 47392))
	r.read(other, claim(t, "Suave real", id, 1))
	if !slices.Contains(r.addresses(id), "192.168.1.20:47392") {
		t.Fatal(r.addresses(id))
	}
	// What comes from outside the home network is not listened to.
	r = records{}
	r.read(net.IPv4(8, 8, 8, 8), claim(t, "Suave far", id, 443))
	if len(r) != 0 {
		t.Fatal(r.addresses(id))
	}
}

func TestFalseAddressesDoNotHoldUpTheSearch(t *testing.T) {
	p := newPhone(t)
	// They take the connection and never say a word.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	candidates := slices.Repeat([]string{silent.Addr().String()}, 20)
	began := time.Now()
	if got := locate(context.Background(), append(candidates, p.address()), p.code()); got != p.address() {
		t.Fatal(got)
	}
	if took := time.Since(began); took > reachTime {
		t.Fatal(took)
	}
	if got := locate(context.Background(), nil, p.code()); got != "" {
		t.Fatal(got)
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
	if err := session.setPhone(Phone{Address: p.address(), Certificate: hex.EncodeToString(p.certificate), Key: p.key}); err != nil {
		t.Fatal(err)
	}
	other.set(func() { other.answer, other.key = "allowed", "other-key" })
	text, failed := a.tool("finish_connecting", nil)
	contains(t, text, "forget")
	if !failed || session.phone().Key != p.key {
		t.Fatal("the phone was replaced")
	}
}
