package main

import (
	"context"
	"net"
	"strconv"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	service = "_suave._tcp.local."
	// searchTime is how long a whole search takes at most, whatever the network sends.
	searchTime = 5 * time.Second
	// mostClaims is how many addresses are tried in one search.
	mostClaims = 256
	// idLength is how much of its certificate's fingerprint a phone announces, in hexadecimal digits.
	idLength = 16
)

var multicast = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// finder looks for the phone whose certificate has a fingerprint that begins with this, and returns the
// address where it answers, or "".
type finder func(ctx context.Context, certificate string) string

// findPhone asks the network with multicast DNS, which Android answers. A phone's name there is made
// from its certificate, so only that name is asked for. Anybody can claim the name; the certificate
// decides. Some networks do not pass the question on; then the user gives the address the phone shows.
func findPhone(ctx context.Context, certificate string) string {
	ctx, cancel := context.WithTimeout(ctx, searchTime)
	defer cancel()
	name, err := dnsmessage.NewName("Suave " + certificate[:idLength] + "." + service)
	if err != nil {
		return ""
	}
	question := dnsmessage.Message{Questions: []dnsmessage.Question{
		{Name: name, Type: dnsmessage.TypeSRV, Class: dnsmessage.ClassINET},
	}}
	data, err := question.Pack()
	if err != nil {
		return ""
	}
	claims := make(chan string)
	listen := func(conn *net.UDPConn) {
		context.AfterFunc(ctx, func() { conn.Close() })
		go hear(ctx, conn, name, claims)
	}
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		// Answers can go to everybody or straight to who asked, depending on the Android version.
		if conn, err := net.ListenMulticastUDP("udp4", &i, multicast); err == nil {
			listen(conn)
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				if conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: n.IP}); err == nil {
					listen(conn)
					go askEverySecond(ctx, conn, data)
				}
			}
		}
	}
	return firstThatIs(ctx, certificate, claims)
}

func askEverySecond(ctx context.Context, conn *net.UDPConn, question []byte) {
	for ctx.Err() == nil {
		conn.WriteToUDP(question, multicast)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// hear passes on every address that claims to be the phone with this name.
func hear(ctx context.Context, conn *net.UDPConn, name dnsmessage.Name, claims chan<- string) {
	buffer := make([]byte, 9000)
	for {
		size, from, err := conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		if address := claimed(from.IP, buffer[:size], name); address != "" {
			select {
			case claims <- address:
			case <-ctx.Done():
				return
			}
		}
	}
}

// claimed is the address in an answer to the search, or "". The phone answers for itself, so where the
// answer came from is where it is.
func claimed(from net.IP, data []byte, name dnsmessage.Name) string {
	var message dnsmessage.Message
	if !atHome(from) || message.Unpack(data) != nil || !message.Response {
		return ""
	}
	for _, r := range append(message.Answers, message.Additionals...) {
		if body, ok := r.Body.(*dnsmessage.SRVResource); ok && r.Header.Name.String() == name.String() && body.Port != 0 {
			return net.JoinHostPort(from.String(), strconv.Itoa(int(body.Port)))
		}
	}
	return ""
}

// firstThatIs tries the addresses side by side as they come, so false ones do not hold up the search, and
// returns the first where the phone with this certificate answers.
func firstThatIs(ctx context.Context, certificate string, claims <-chan string) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tried := map[string]bool{}
	found := make(chan string, mostClaims)
	for {
		select {
		case address := <-claims:
			if tried[address] || len(tried) >= mostClaims {
				continue
			}
			tried[address] = true
			go func() {
				if reachable(ctx, &Phone{Address: address, Certificate: certificate}) == nil {
					found <- address
				}
			}()
		case address := <-found:
			return address
		case <-ctx.Done():
			return ""
		}
	}
}

// atHome tells whether an address can be one in the user's own network, or this computer.
func atHome(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback()
}
