package main

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	service    = "_suave._tcp.local."
	searchTime = 3 * time.Second
	othersTime = 400 * time.Millisecond
	// mostPhones is how many are remembered in one search, whatever the network sends.
	mostPhones = 64
)

var multicast = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// idLength is how much of its certificate's fingerprint a phone announces, in hexadecimal digits.
const idLength = 16

// finder looks for the phone with this id in the network and returns the addresses that claim to be it.
// Anybody can claim that; the certificate decides.
type finder func(ctx context.Context, id string) []string

// findPhones asks with multicast DNS, which Android answers. Some networks do not pass it on; then
// the user gives the address the phone shows.
func findPhones(ctx context.Context, id string) []string {
	ctx, cancel := context.WithTimeout(ctx, searchTime)
	defer cancel()
	type packet struct {
		from net.IP
		data []byte
	}
	packets := make(chan packet)
	var readers sync.WaitGroup
	listen := func(conn *net.UDPConn) {
		readers.Add(1)
		go func() {
			defer readers.Done()
			buffer := make([]byte, 9000)
			for {
				n, from, err := conn.ReadFromUDP(buffer)
				if err != nil {
					return
				}
				select {
				case packets <- packet{from.IP, append([]byte(nil), buffer[:n]...)}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	var askers, conns []*net.UDPConn
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		// Answers can go to everybody or straight to who asked, depending on the Android version.
		if conn, err := net.ListenMulticastUDP("udp4", &i, multicast); err == nil {
			conns = append(conns, conn)
			listen(conn)
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				if conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: n.IP}); err == nil {
					askers = append(askers, conn)
					conns = append(conns, conn)
					listen(conn)
				}
			}
		}
	}
	defer func() {
		cancel()
		for _, conn := range conns {
			conn.Close()
		}
		readers.Wait()
	}()
	send := func(questions ...dnsmessage.Question) {
		query := dnsmessage.Message{Questions: questions}
		if data, err := query.Pack(); err == nil {
			for _, conn := range askers {
				conn.WriteToUDP(data, multicast)
			}
		}
	}
	question := func(name dnsmessage.Name, kind dnsmessage.Type) dnsmessage.Question {
		return dnsmessage.Question{Name: name, Type: kind, Class: dnsmessage.ClassINET}
	}
	again := time.NewTicker(time.Second)
	defer again.Stop()
	everybody := question(dnsmessage.MustNewName(service), dnsmessage.TypePTR)
	send(everybody)

	seen := records{}
	// The first to answer need not be the phone, so others get a moment as well.
	var enough <-chan time.Time
	for {
		select {
		case <-enough:
			return seen.addresses(id)
		case <-ctx.Done():
			return seen.addresses(id)
		case <-again.C:
			send(everybody)
			for _, name := range seen.incomplete() {
				send(question(name, dnsmessage.TypeSRV), question(name, dnsmessage.TypeTXT))
			}
		case p := <-packets:
			seen.read(p.from, p.data)
			if enough == nil && len(seen.addresses(id)) > 0 {
				enough = time.After(othersTime)
			}
		}
	}
}

// record is one phone as far as its answers say.
type record struct {
	name dnsmessage.Name
	from net.IP
	port uint16
	id   string
}

type records map[string]*record

func (r records) of(name dnsmessage.Name) *record {
	key := strings.ToLower(name.String())
	if !strings.HasSuffix(key, "."+service) {
		return nil
	}
	if r[key] == nil && len(r) >= mostPhones {
		return nil
	}
	if r[key] == nil {
		r[key] = &record{name: name}
	}
	return r[key]
}

func (r records) read(from net.IP, data []byte) {
	var message dnsmessage.Message
	if message.Unpack(data) != nil || !message.Response {
		return
	}
	for _, resource := range append(message.Answers, message.Additionals...) {
		switch body := resource.Body.(type) {
		case *dnsmessage.PTRResource:
			r.of(body.PTR)
		case *dnsmessage.SRVResource:
			if phone := r.of(resource.Header.Name); phone != nil {
				// The phone answers for itself, so where the answer came from is where it is.
				phone.from, phone.port = from, body.Port
			}
		case *dnsmessage.TXTResource:
			if phone := r.of(resource.Header.Name); phone != nil {
				for _, text := range body.TXT {
					if id, ok := strings.CutPrefix(text, "id="); ok {
						phone.id = id
					}
				}
			}
		}
	}
}

func (r records) incomplete() (names []dnsmessage.Name) {
	for _, phone := range r {
		if phone.port == 0 || phone.id == "" {
			names = append(names, phone.name)
		}
	}
	return names
}

func (r records) addresses(id string) (found []string) {
	for _, phone := range r {
		if phone.port != 0 && phone.id != "" && phone.id == id {
			found = append(found, net.JoinHostPort(phone.from.String(), strconv.Itoa(int(phone.port))))
		}
	}
	return found
}
