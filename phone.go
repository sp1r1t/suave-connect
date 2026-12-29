package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	reachTime = 3 * time.Second
	// A change of a large Board takes the phone a moment.
	answerTime  = 90 * time.Second
	answerLimit = 32 << 20
	// codeLength is how much of the fingerprint the user carries over, in hexadecimal digits.
	codeLength = 20
)

var (
	errOtherPhone = errors.New("another device answered at this address")
	errAway       = errors.New("the phone did not answer")
)

// status is an answer other than 200 or 202.
type status int

func (s status) Error() string { return fmt.Sprintf("the phone answered %d", int(s)) }

// client speaks to the phone whose certificate has a fingerprint that begins with this, and to nothing
// else. That is the whole fingerprint for a connected phone, and the code from Suave's screen before.
// seen, if not nil, learns the whole.
func client(certificate string, seen *string) *http.Client {
	return &http.Client{
		// The phone never sends anybody elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			// Not through a proxy: the phone is in this network.
			Proxy:             nil,
			DisableKeepAlives: true,
			DialContext:       (&net.Dialer{Timeout: reachTime}).DialContext,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				// No authority vouches for a phone. VerifyConnection checks for the very certificate.
				InsecureSkipVerify: true,
				VerifyConnection: func(state tls.ConnectionState) error {
					if len(state.PeerCertificates) == 0 {
						return errOtherPhone
					}
					sum := sha256.Sum256(state.PeerCertificates[0].Raw)
					whole := hex.EncodeToString(sum[:])
					if len(certificate) < codeLength || !strings.HasPrefix(whole, certificate) {
						return errOtherPhone
					}
					if seen != nil {
						*seen = whole
					}
					return nil
				},
			},
			TLSHandshakeTimeout: reachTime,
		},
	}
}

// post sends one message and returns the answer's body. An answer that is not 200 or 202 is a status.
func post(ctx context.Context, c *http.Client, url, key string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	answer, err := c.Do(request)
	if err != nil {
		if errors.Is(err, errOtherPhone) {
			return nil, errOtherPhone
		}
		return nil, fmt.Errorf("%w: %v", errAway, err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(io.LimitReader(answer.Body, answerLimit))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errAway, err)
	}
	if answer.StatusCode != http.StatusOK && answer.StatusCode != http.StatusAccepted {
		return nil, status(answer.StatusCode)
	}
	return text, nil
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

// reachable tells whether something listens at the address. A request that may change something is
// only ever sent once, so where the phone is has to be clear before.
func reachable(ctx context.Context, p *Phone) error {
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: reachTime},
		Config:    client(p.Certificate, nil).Transport.(*http.Transport).TLSClientConfig,
	}
	ctx, cancel := context.WithTimeout(ctx, reachTime)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "tcp", p.Address)
	if err != nil {
		if errors.Is(err, errOtherPhone) {
			return errOtherPhone
		}
		return fmt.Errorf("%w: %v", errAway, err)
	}
	conn.Close()
	return nil
}

// locate returns the one of these addresses where the phone with this certificate answers, or "".
// Several are tried at once, so false ones do not hold up the search.
func locate(ctx context.Context, candidates []string, certificate string) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	next := make(chan string, len(candidates))
	for _, address := range candidates {
		next <- address
	}
	close(next)
	found := make(chan string, 1)
	var all sync.WaitGroup
	for range min(len(candidates), 32) {
		all.Go(func() {
			for address := range next {
				if ctx.Err() != nil {
					return
				}
				if reachable(ctx, &Phone{Address: address, Certificate: certificate}) == nil {
					select {
					case found <- address:
					default:
					}
					cancel()
				}
			}
		})
	}
	all.Wait()
	select {
	case address := <-found:
		return address
	default:
		return ""
	}
}

// ask sends a request to the connected phone and looks for it in the network when it is not where
// it was.
func ask(ctx context.Context, store *Store, find finder, method string, params any) (json.RawMessage, error) {
	p := store.phone()
	if p == nil {
		return nil, errNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	if err := reachable(ctx, p); err != nil {
		address := locate(ctx, find(ctx, p.Certificate[:idLength]), p.Certificate)
		if address == "" {
			return nil, err
		}
		p.Address = address
		store.change(p.Key, func(kept *Phone) { kept.Address = address })
	}
	text, err := post(ctx, client(p.Certificate, nil), "https://"+p.Address+"/mcp", p.Key, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(text, &answer); err != nil {
		return nil, errors.New("the phone's answer could not be read")
	}
	if answer.Error != nil {
		return nil, answer.Error
	}
	return answer.Result, nil
}
