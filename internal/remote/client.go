package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"switcher/internal/sysload"
)

type clientFile struct {
	HostName    string    `json:"host_name"`
	Addresses   []string  `json:"addresses"`
	Port        int       `json:"port"`
	Fingerprint string    `json:"fingerprint"`
	DeviceID    string    `json:"device_id"`
	Token       string    `json:"token"`
	PairedAt    time.Time `json:"paired_at"`
	// LocalOnly keeps the pairing but stops relying on the host: this
	// Switcher uses its own accounts and routing until it is turned off.
	LocalOnly bool `json:"local_only,omitempty"`
}

// ClientStatus describes the host this Switcher is paired with, if any.
// Connected means paired; LocalOnly means paired but not relying on the host.
type ClientStatus struct {
	Connected bool      `json:"connected"`
	LocalOnly bool      `json:"local_only,omitempty"`
	HostName  string    `json:"host_name,omitempty"`
	Address   string    `json:"address,omitempty"`
	Reachable bool      `json:"reachable"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
	// Away means the host stopped answering, so this Switcher works with its
	// own accounts by itself until the host answers again (AwaySince).
	Away      bool      `json:"away,omitempty"`
	AwaySince time.Time `json:"away_since,omitempty"`
}

// While the host does not answer for failoverAfter, this Switcher works with
// its own accounts, as if set to work without it, and checks the host every
// hostProbeEvery; after returnAfter answers in a row it uses the host again.
// Nothing is copied from the host: its accounts and tokens stay there.
var (
	failoverAfter  = 30 * time.Second
	hostProbeEvery = 15 * time.Second
	returnAfter    = 2
)

// Client forwards this Switcher's accounts and provider traffic to a host.
type Client struct {
	dir           string
	managementKey string
	mu            sync.Mutex
	cfg           *clientFile
	transport     *http.Transport
	lastGood      string
	reachable     bool
	lastErr       string
	checkedAt     time.Time
	hostState     map[string]any
	hostRead      bool // the last read of hostState succeeded
	// failingSince is the first failure to reach the host in a row; away is
	// set once that lasts failoverAfter (see failoverAfter).
	failingSince time.Time
	away         bool
	awaySince    time.Time
	answered     int // host answers in a row while away
	onChange     func(bool)
	refreshedAt  time.Time
	tailnet      func(ctx context.Context, address string) (net.Conn, bool, error)
	// identified dials through the add-on and says which node the tunnel
	// reached; system asks the Tailscale app. Both serve pairing without a
	// code, and tests replace them.
	identified func(ctx context.Context, address string) (net.Conn, *tailnetIdentity, bool, error)
	system     *systemTailscale
	dialDirect func(ctx context.Context, network, address string) (net.Conn, error)
	// ownTailnet lists this computer's own Tailscale addresses.
	ownTailnet func() ([]string, error)
	// hostInstalling is set while this Mac waits on the host's install.
	hostInstalling atomic.Bool
	// hostReading is set while a read of the host's state runs on its own.
	hostReading atomic.Bool
	// skill is the host's skill as last read, for the settings page.
	skill skillCache
	usage usageCache
	// fleet keeps the host's last answer about every computer's load.
	fleet fleetCache
	// CallbackReady checks that this computer's own OAuth callback port is
	// held by Switcher before a remote browser sign-in is offered to the user.
	CallbackReady func(signInURL string) error
}

// UseTailnet reaches tailnet addresses through the Tailscale add-on.
func (c *Client) UseTailnet(dial func(ctx context.Context, address string) (net.Conn, bool, error)) {
	c.mu.Lock()
	c.tailnet = dial
	c.mu.Unlock()
}

// IdentifyThrough has the Tailscale add-on say which node a tunnel reaches,
// for pairing without a code.
func (c *Client) IdentifyThrough(t *Tailnet) {
	c.mu.Lock()
	c.identified = t.dialIdentified
	c.ownTailnet = func() ([]string, error) {
		ips, err := localTailnetIPs()
		return append(ips, t.Addresses()...), err
	}
	c.mu.Unlock()
}

// NewClient loads a saved pairing from dir. managementKey authenticates this
// Switcher's own T3 Code hub requests before they are forwarded.
func NewClient(dir, managementKey string) *Client {
	c := &Client{dir: dir, managementKey: managementKey, system: newSystemTailscale(),
		dialDirect: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, ownTailnet: localTailnetIPs}
	var cfg clientFile
	if err := readJSON(c.path(), &cfg); err == nil && cfg.Token != "" && cfg.Fingerprint != "" && len(cfg.Addresses) > 0 {
		c.setLocked(&cfg)
	}
	return c
}

func (c *Client) path() string { return filepath.Join(c.dir, "client.json") }

// OnChange is called with true when this Switcher starts using a host and
// false when it stops (disconnected, or local only), including once now for
// the saved state.
func (c *Client) OnChange(fn func(connected bool)) {
	c.mu.Lock()
	c.onChange = fn
	connected := c.usingHostLocked()
	c.mu.Unlock()
	fn(connected)
}

func (c *Client) usingHostLocked() bool { return c.cfg != nil && !c.cfg.LocalOnly && !c.away }

func (c *Client) setLocked(cfg *clientFile) {
	c.cfg = cfg
	c.transport = nil
	c.hostState, c.hostRead = nil, false
	c.lastGood = ""
	c.failingSince, c.away, c.awaySince, c.answered = time.Time{}, false, time.Time{}, 0
	if cfg != nil {
		c.transport = c.newTransport(cfg)
	}
}

func (c *Client) newTransport(cfg *clientFile) *http.Transport {
	return &http.Transport{
		Proxy:               nil,
		DialContext:         c.dial,
		TLSClientConfig:     pinned(cfg.Fingerprint),
		TLSHandshakeTimeout: 5 * time.Second,
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		// Notice a connection that died with sleep or a network change.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second},
	}
}

// pinned accepts exactly the host certificate that was paired.
func pinned(fp string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || fingerprint(cs.PeerCertificates[0].Raw) != fp {
				return errors.New("this is not the paired Switcher host")
			}
			return nil
		}}
}

// dial races the host's addresses, the one that worked last first and the
// others shortly after, so moving between home Wi-Fi and Tailscale needs no
// reconfiguration and a stale address costs no waiting.
func (c *Client) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	c.mu.Lock()
	if c.cfg == nil {
		c.mu.Unlock()
		return nil, errors.New("no Switcher host connected")
	}
	port := c.cfg.Port
	viaTailnet := c.tailnet
	addresses := append([]string(nil), c.cfg.Addresses...)
	if c.lastGood != "" {
		addresses = append([]string{c.lastGood}, addresses...)
	}
	c.mu.Unlock()
	conn, address, err := raceDial(ctx, network, port, addresses, viaTailnet)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.lastGood = address
	c.mu.Unlock()
	return conn, nil
}

// raceDial connects to the first of addresses that answers on port.
func raceDial(ctx context.Context, network string, port int, addresses []string, viaTailnet func(context.Context, string) (net.Conn, bool, error)) (net.Conn, string, error) {
	var unique []string
	seen := map[string]bool{}
	for _, a := range addresses {
		if !seen[a] {
			seen[a] = true
			unique = append(unique, a)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	type result struct {
		conn    net.Conn
		address string
		err     error
	}
	results := make(chan result, len(unique))
	for i, address := range unique {
		go func(i int, address string) {
			select {
			case <-time.After(time.Duration(i) * 250 * time.Millisecond):
			case <-ctx.Done():
				results <- result{err: ctx.Err()}
				return
			}
			target := net.JoinHostPort(address, strconv.Itoa(port))
			var conn net.Conn
			var err error
			handled := false
			if viaTailnet != nil {
				conn, handled, err = viaTailnet(ctx, target)
			}
			if !handled {
				d := net.Dialer{KeepAlive: 30 * time.Second}
				conn, err = d.DialContext(ctx, network, target)
			}
			results <- result{conn, address, err}
		}(i, address)
	}
	var lastErr error
	for range unique {
		r := <-results
		if r.err == nil {
			cancel()
			// Close the slower winners that still arrive.
			go func(left int) {
				for ; left > 0; left-- {
					if late := <-results; late.conn != nil {
						late.conn.Close()
					}
				}
			}(len(unique) - 1)
			return r.conn, r.address, nil
		}
		lastErr = r.err
	}
	return nil, "", fmt.Errorf("the Switcher host is unreachable: %w", lastErr)
}

// Connected reports whether this Switcher uses a host right now: paired, and
// not set to work locally.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usingHostLocked()
}

// UsesHostByChoice reports that this Switcher is set to use its paired host,
// also while it works alone because the host is not answering.
func (c *Client) UsesHostByChoice() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg != nil && !c.cfg.LocalOnly
}

// Paired reports whether a host is paired, whether or not it is in use.
func (c *Client) Paired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg != nil
}

// SetLocalOnly stops relying on the paired host (true) or uses it again
// (false), without unpairing. The choice survives restarts. While local
// only, nothing is forwarded and this Switcher refreshes its own accounts.
func (c *Client) SetLocalOnly(on bool) (ClientStatus, error) {
	c.mu.Lock()
	if c.cfg == nil {
		c.mu.Unlock()
		return ClientStatus{}, errors.New("this Switcher is not paired with a host")
	}
	if c.cfg.LocalOnly == on {
		c.mu.Unlock()
		return c.Status(), nil
	}
	updated := *c.cfg
	updated.LocalOnly = on
	if err := writeJSON(c.path(), &updated); err != nil {
		c.mu.Unlock()
		return ClientStatus{}, err
	}
	c.cfg = &updated
	if on && c.transport != nil {
		// Requests already on their way finish; nothing new goes out.
		c.transport.CloseIdleConnections()
	}
	if !on {
		c.reachable, c.lastErr = false, ""
	}
	// The user's choice replaces a failover either way: using the host again
	// starts from a clean slate, and working without it is not "away".
	c.failingSince, c.away, c.awaySince, c.answered = time.Time{}, false, time.Time{}, 0
	onChange := c.onChange
	c.mu.Unlock()
	if onChange != nil {
		onChange(!on)
	}
	return c.Status(), nil
}

// Status reports the connected host and whether it answered recently.
func (c *Client) Status() ClientStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg == nil {
		return ClientStatus{}
	}
	address := c.lastGood
	if address == "" {
		address = c.cfg.Addresses[0]
	}
	return ClientStatus{Connected: true, LocalOnly: c.cfg.LocalOnly, HostName: plainText(c.cfg.HostName), Address: address, Reachable: c.reachable, Error: c.lastErr, CheckedAt: c.checkedAt,
		Away: c.away && !c.cfg.LocalOnly, AwaySince: c.awaySince}
}

// target splits an address the user entered, such as studio.local or
// 100.101.2.3:8788, into the host and its port.
func target(address string, port int) (string, int, error) {
	address = strings.TrimSpace(address)
	if host, p, err := net.SplitHostPort(address); err == nil {
		address = host
		if n, err := strconv.Atoi(p); err == nil {
			port = n
		}
	}
	if address == "" {
		return "", 0, errors.New("enter the host's address")
	}
	if strings.ContainsAny(address, " \t\r\n/") || len(address) > 253 {
		return "", 0, errors.New("that is not a host address")
	}
	if port == 0 {
		port = DefaultPort
	}
	if port < 1 || port > 65535 {
		return "", 0, errors.New("that is not a port")
	}
	return address, port, nil
}

// Connect pairs with the host at address using the code it shows. Any
// earlier pairing stays in place until the new one is saved.
func (c *Client) Connect(ctx context.Context, address string, port int, code, deviceName string) (ClientStatus, error) {
	address, port, err := target(address, port)
	if err != nil {
		return ClientStatus{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Tailscale addresses go through the add-on when it runs.
	c.mu.Lock()
	viaTailnet := c.tailnet
	c.mu.Unlock()
	dialRaw := func(ctx context.Context, _, addr string) (net.Conn, error) {
		if viaTailnet != nil {
			if conn, handled, err := viaTailnet(ctx, addr); handled {
				return conn, err
			}
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	}
	// Read the host's certificate, then prove the code against exactly it.
	var fp string
	raw, err := dialRaw(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return ClientStatus{}, fmt.Errorf("could not reach a Switcher at %s: is sharing turned on there?", address)
	}
	conn := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true})
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return ClientStatus{}, fmt.Errorf("could not reach a Switcher at %s: is sharing turned on there?", address)
	}
	if certs := conn.ConnectionState().PeerCertificates; len(certs) > 0 {
		fp = fingerprint(certs[0].Raw)
	}
	conn.Close()
	if fp == "" {
		return ClientStatus{}, errors.New("the host did not present a certificate")
	}
	cfg := &clientFile{Addresses: []string{address}, Port: port, Fingerprint: fp}
	key, err := pairingKey(code, fp)
	if err != nil {
		return ClientStatus{}, err
	}
	nonce := randomHex(16)
	body, _ := json.Marshal(pairRequest{Name: deviceName, Nonce: nonce, Proof: pairingProof(key, "client", nonce)})
	transport := &http.Transport{Proxy: nil, DialContext: dialRaw, TLSClientConfig: pinned(fp)}
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+net.JoinHostPort(address, strconv.Itoa(port))+"/remote/pair", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return ClientStatus{}, fmt.Errorf("pairing failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&e)
		// Whatever answers at the address wrote this, before any proof.
		if e.Error = strings.TrimSpace(plainText(e.Error)); e.Error == "" {
			e.Error = "the host refused the pairing"
		}
		return ClientStatus{}, errors.New(e.Error)
	}
	var paired pairResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&paired); err != nil || paired.Token == "" {
		return ClientStatus{}, errors.New("the host sent an invalid pairing reply")
	}
	// Only a host that knows the code can answer this; anything else is a
	// device pretending to be the host.
	if !hmac.Equal([]byte(paired.HostProof), []byte(pairingProof(key, "host", nonce))) {
		return ClientStatus{}, errors.New("this is not the Switcher you meant to pair with; check the code and address")
	}
	cfg.HostName, cfg.DeviceID, cfg.Token, cfg.PairedAt = plainText(paired.HostName), paired.DeviceID, paired.Token, time.Now().UTC()
	if !hexToken(paired.Token, 64) || !hexToken(paired.DeviceID, 16) {
		return ClientStatus{}, errors.New("the host sent an invalid pairing reply")
	}
	// Only what reads as a host name or an address is kept to dial later.
	for _, a := range paired.Addresses {
		if a != address && plainHost(a) && len(cfg.Addresses) < 12 {
			cfg.Addresses = append(cfg.Addresses, a)
		}
	}
	return c.adopt(cfg, address)
}

// NeedsCodeError says a host cannot be paired without a code, and why. The
// pairing code works as before.
type NeedsCodeError struct{ Reason string }

func (e *NeedsCodeError) Error() string { return e.Reason }

// ConnectTailnet pairs with the host at address over Tailscale, without a
// code. Tailscale vouches for the host first: this computer's own Tailscale
// (the add-on, or the Tailscale app) must say that the very node this
// connection reaches belongs to the same Tailscale user, in the same
// tailnet, untagged and not shared in. The certificate presented on that
// same connection is the one pinned, and the pairing request travels over
// it, so no other machine can step in between. Any earlier pairing stays in
// place until the new one is saved. A *NeedsCodeError says the host needs a
// code.
func (c *Client) ConnectTailnet(ctx context.Context, address string, port int, deviceName string) (ClientStatus, error) {
	address, port, err := target(address, port)
	if err != nil {
		return ClientStatus{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cfg, err := c.pairTailnet(ctx, address, port, deviceName)
	if err != nil {
		return ClientStatus{}, err
	}
	return c.adopt(cfg, address)
}

func (c *Client) pairTailnet(ctx context.Context, address string, port int, deviceName string) (*clientFile, error) {
	if !onTailnet(address) {
		return nil, &NeedsCodeError{"Without a code, Switcher connects only over Tailscale. Enter the code shown on " + address + ", or use its Tailscale name."}
	}
	raw, id, err := c.dialVerified(ctx, net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	if why := notOwnDevice(*id); why != "" {
		return nil, &NeedsCodeError{fmt.Sprintf("%s needs a pairing code: %s.", address, why)}
	}
	// Whatever listens on this computer is no host to trust without a
	// code: any account here could run it.
	c.mu.Lock()
	ownTailnet, system := c.ownTailnet, c.system
	c.mu.Unlock()
	if own, err := ownTailnet(); err != nil || hasAddress(own, id.Peer.Addr) {
		return nil, &NeedsCodeError{fmt.Sprintf("%s needs a pairing code: that is this computer itself.", address)}
	}
	// So is the Tailscale app's node here, also without a network interface
	// (userspace networking). If Tailscale is here but cannot say, no.
	if app, err := system.isAppNode(ctx, id.Peer); err != nil {
		return nil, &NeedsCodeError{fmt.Sprintf("Tailscale on this computer could not confirm who %s is, so it needs a pairing code.", address)}
	} else if app {
		return nil, &NeedsCodeError{fmt.Sprintf("%s needs a pairing code: that is this computer itself.", address)}
	}
	// A name must lead to the device of that name, whatever answered for
	// it in DNS.
	if _, err := netip.ParseAddr(address); err != nil && !strings.EqualFold(strings.TrimSuffix(address, "."), id.Peer.Name) {
		return nil, &NeedsCodeError{fmt.Sprintf("%s answered as %s on Tailscale, so it needs a pairing code.", address, id.Peer.Name)}
	}
	// TLS on this same connection: its certificate is the one pinned.
	var fp string
	conn := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, NextProtos: []string{"http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the host did not present a certificate")
			}
			fp = fingerprint(cs.PeerCertificates[0].Raw)
			return nil
		}})
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	if err := conn.HandshakeContext(ctx); err != nil || fp == "" {
		return nil, fmt.Errorf("could not reach a Switcher at %s: is sharing turned on there?", address)
	}
	install, err := c.installID()
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{"name": deviceName, "install": install})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/remote/pair/tailnet", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	if err := req.Write(conn); err != nil {
		return nil, fmt.Errorf("pairing failed: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return nil, fmt.Errorf("pairing failed: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusUnauthorized, http.StatusNotFound:
		// Refused, or a Switcher from before pairing without a code.
		return nil, &NeedsCodeError{fmt.Sprintf("%s did not let this computer in without a code. Enter the code shown on it.", address)}
	case http.StatusConflict:
		return nil, &NeedsCodeError{fmt.Sprintf("Too many Switchers on this device are paired with %s. Remove one there (Settings → Share between Macs), or enter a code shown on it.", address)}
	default:
		return nil, fmt.Errorf("pairing failed: the host answered %d", resp.StatusCode)
	}
	var paired pairResponse
	if err := decodeOne(resp.Body, 64<<10, &paired); err != nil || !tokenShape.MatchString(paired.Token) || !validID(paired.DeviceID) {
		return nil, errors.New("the host sent an invalid pairing reply")
	}
	cfg := &clientFile{HostName: plainText(paired.HostName), Addresses: []string{address}, Port: port, Fingerprint: fp,
		DeviceID: paired.DeviceID, Token: paired.Token, PairedAt: time.Now().UTC()}
	for _, a := range paired.Addresses {
		if a != address && plainHost(a) && len(cfg.Addresses) < 12 {
			cfg.Addresses = append(cfg.Addresses, a)
		}
	}
	if cfg.HostName == "" {
		cfg.HostName = address
	}
	return cfg, nil
}

var tokenShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

// installID is this Switcher's own random id, kept across pairings. A host
// replaces a pairing without a code only when the same Switcher on the same
// Tailscale device pairs again, so two Switchers behind one device, such as
// two accounts sharing the computer's Tailscale, keep both of theirs.
func (c *Client) installID() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := filepath.Join(c.dir, "install.json")
	var f struct {
		ID string `json:"id"`
	}
	if readJSON(path, &f) == nil && installShape.MatchString(f.ID) {
		return f.ID, nil
	}
	f.ID = randomHex(16)
	if err := writeJSON(path, f); err != nil {
		return "", fmt.Errorf("could not save this Switcher's id: %w", err)
	}
	return f.ID, nil
}

// dialVerified connects to target over Tailscale and returns what this
// computer's own Tailscale says about the node the connection reached:
// through the add-on, which names the node its tunnel reached, or directly
// through the Tailscale app, asked about the exact address the connection
// went to, which must leave from this computer's own Tailscale address.
func (c *Client) dialVerified(ctx context.Context, target string) (net.Conn, *tailnetIdentity, error) {
	host, _, _ := net.SplitHostPort(target)
	unreachable := fmt.Errorf("could not reach a Switcher at %s: is sharing turned on there?", host)
	unknown := &NeedsCodeError{fmt.Sprintf("Tailscale on this computer could not confirm who %s is, so it needs a pairing code.", host)}
	c.mu.Lock()
	identified, system, dialDirect := c.identified, c.system, c.dialDirect
	c.mu.Unlock()
	if identified != nil {
		conn, id, handled, err := identified(ctx, target)
		if handled {
			if err != nil {
				return nil, nil, unreachable
			}
			if id == nil {
				conn.Close()
				return nil, nil, unknown
			}
			return conn, id, nil
		}
	}
	conn, err := dialDirect(ctx, "tcp", target)
	if err != nil {
		return nil, nil, unreachable
	}
	remote, ok := parseAddr(conn.RemoteAddr().String())
	if !ok || !onTailnetIP(remote) || system == nil {
		conn.Close()
		return nil, nil, unknown
	}
	self, err := system.selfNode(ctx)
	if err != nil || !hasAddress(self.IPs, conn.LocalAddr().String()) {
		conn.Close()
		return nil, nil, unknown
	}
	peer, err := system.whois(ctx, remote.String())
	if err != nil {
		conn.Close()
		return nil, nil, unknown
	}
	id := tailnetIdentity{Self: self, Peer: peer}
	if cleanIdentity(&id) != nil {
		conn.Close()
		return nil, nil, unknown
	}
	return conn, &id, nil
}

// adopt saves a new pairing in place of any earlier one, under the lock, so
// an address refresh for an older pairing cannot overwrite it. Only then is
// an earlier host told to drop this computer's pairing.
func (c *Client) adopt(cfg *clientFile, address string) (ClientStatus, error) {
	c.mu.Lock()
	if err := writeJSON(c.path(), cfg); err != nil {
		c.mu.Unlock()
		return ClientStatus{}, err
	}
	previous, viaTailnet := c.cfg, c.tailnet
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	c.setLocked(cfg)
	c.lastGood, c.reachable, c.lastErr, c.checkedAt, c.refreshedAt = address, true, "", time.Now(), time.Time{}
	onChange := c.onChange
	c.mu.Unlock()
	c.forgetSkill() // the earlier host's
	c.forgetUsage()
	if previous != nil {
		go leave(previous, viaTailnet)
	}
	if onChange != nil {
		onChange(true)
	}
	return c.Status(), nil
}

// leave tells a host this computer no longer uses it, so it drops the
// pairing and its token, if it answers within a few seconds. The pairing is
// already gone here either way.
func leave(cfg *clientFile, viaTailnet func(context.Context, string) (net.Conn, bool, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	transport := &http.Transport{Proxy: nil, TLSClientConfig: pinned(cfg.Fingerprint), DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, _, err := raceDial(ctx, network, cfg.Port, cfg.Addresses, viaTailnet)
			return conn, err
		}}
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/remote/unpair", nil)
	req.Header.Set(DeviceHeader, cfg.Token)
	if resp, err := transport.RoundTrip(req); err == nil {
		resp.Body.Close()
	}
}

// IsPairedHost reports whether address is one of the paired host's.
func (c *Client) IsPairedHost(address string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")) }
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg == nil {
		return false
	}
	for _, a := range append([]string{c.lastGood}, c.cfg.Addresses...) {
		if a != "" && norm(a) == norm(address) {
			return true
		}
	}
	return false
}

// Disconnect forgets the host; this Switcher uses its own accounts again.
// The host is told to drop the pairing as well, if it answers.
func (c *Client) Disconnect() error {
	c.mu.Lock()
	if err := os.Remove(c.path()); err != nil && !os.IsNotExist(err) {
		c.mu.Unlock()
		return err
	}
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	previous, viaTailnet := c.cfg, c.tailnet
	c.setLocked(nil)
	c.reachable, c.lastErr = false, ""
	onChange := c.onChange
	c.mu.Unlock()
	c.forgetSkill()
	c.forgetUsage()
	if previous != nil {
		go leave(previous, viaTailnet)
	}
	if onChange != nil {
		onChange(false)
	}
	return nil
}

func (c *Client) note(err error) {
	// A request its caller gave up on says nothing about the host.
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	now := time.Now()
	c.mu.Lock()
	c.checkedAt = now
	c.reachable = err == nil
	c.lastErr = ""
	if err != nil {
		c.lastErr = err.Error()
	}
	// Failures only start the clock; the watch confirms with the host itself
	// before working alone (see Watch), so a slow or failing route alone
	// never moves this computer off a host that answers.
	if err == nil {
		c.failingSince = time.Time{}
	} else if c.failingSince.IsZero() {
		c.failingSince = now
	}
	c.mu.Unlock()
}

// Watch checks the host now and then until ctx ends: while the host is in
// use and nothing reached it lately or requests to it fail, and while away
// from it. The same check decides both ways: once it has failed for
// failoverAfter, this computer works alone; after returnAfter answers in a
// row, it uses the host again. A host that refuses this device is not
// "away": pairing again is the cure, and the status says so.
func (c *Client) Watch(ctx context.Context) {
	t := time.NewTicker(hostProbeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		cfg := c.cfg
		paired := cfg != nil && !cfg.LocalOnly
		idle := !c.away && c.failingSince.IsZero() && time.Since(c.checkedAt) < hostProbeEvery
		c.mu.Unlock()
		if !paired || idle {
			continue
		}
		err, rejected := c.probe(ctx)
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		var change func(bool)
		connected := false
		c.mu.Lock()
		if c.cfg != cfg || c.cfg.LocalOnly {
			// Paired again, or set to work alone, while the check ran.
			c.mu.Unlock()
			continue
		}
		c.checkedAt, c.reachable, c.lastErr = now, err == nil, ""
		if err != nil {
			c.lastErr = err.Error()
		}
		switch {
		case c.away && err == nil:
			if c.answered++; c.answered >= returnAfter {
				c.comeBackLocked()
				change, connected = c.onChange, true
			}
		case c.away:
			c.answered = 0
		case err == nil || rejected:
			c.failingSince = time.Time{}
		case c.failingSince.IsZero():
			c.failingSince = now
		case now.Sub(c.failingSince) >= failoverAfter:
			c.away, c.awaySince, c.answered = true, now, 0
			if c.transport != nil {
				c.transport.CloseIdleConnections()
			}
			change = c.onChange
		}
		c.mu.Unlock()
		if change != nil {
			change(connected)
		}
	}
}

// TryHost checks the host at once while away from it, and uses it again if
// it answers.
func (c *Client) TryHost(ctx context.Context) error {
	if err, _ := c.probe(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	var back func(bool)
	if c.away && c.cfg != nil && !c.cfg.LocalOnly {
		c.comeBackLocked()
		back = c.onChange
	}
	c.mu.Unlock()
	if back != nil {
		back(true)
	}
	return nil
}

// comeBackLocked uses the host again after it answered.
func (c *Client) comeBackLocked() {
	c.away, c.awaySince, c.answered, c.failingSince = false, time.Time{}, 0, time.Time{}
	c.reachable, c.lastErr, c.checkedAt = true, "", time.Now()
	c.hostState, c.hostRead = nil, false
}

// probe asks the host who it is: a small request that it answers only to
// this paired device. rejected means the host answered but no longer
// accepts this device.
func (c *Client) probe(ctx context.Context) (err error, rejected bool) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/remote/hello", nil)
	if err != nil {
		return err, false
	}
	resp, err := c.send(req, true)
	if err != nil {
		return fmt.Errorf("the Switcher host is unreachable: %w", err), false
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	switch {
	case resp.Header.Get(rejectedHeader) != "":
		return errors.New("the host no longer accepts this Mac; pair again"), true
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("the host answered %d", resp.StatusCode), false
	}
	return nil, false
}

// do sends one request to the host as this paired device.
func (c *Client) do(req *http.Request) (*http.Response, error) { return c.send(req, false) }

// send is do; explicit requests, such as updating the host, reach it also
// while this Mac works without it, since they are not routing.
func (c *Client) send(req *http.Request, explicit bool) (*http.Response, error) {
	c.mu.Lock()
	cfg, transport := c.cfg, c.transport
	c.mu.Unlock()
	if cfg == nil {
		return nil, errors.New("no Switcher host connected")
	}
	if cfg.LocalOnly && !explicit {
		return nil, errors.New("this Switcher is set to work without its host")
	}
	req.URL.Scheme, req.URL.Host, req.Host = "https", "switcher-host", "switcher-host"
	req.Header.Set(DeviceHeader, cfg.Token)
	resp, err := transport.RoundTrip(req)
	if explicit {
		return resp, err // says nothing about routing to the host
	}
	c.note(err)
	if err == nil && resp.Header.Get(rejectedHeader) != "" {
		c.note(errors.New("the host no longer accepts this Mac; pair again"))
	}
	return resp, err
}

// HostUpdate is the paired host's Switcher version and update state.
// Remote says the host takes updates from here: Switcher 1.21.0 and later.
type HostUpdate struct {
	Host      string           `json:"host"`
	Current   string           `json:"current,omitempty"`
	Latest    string           `json:"latest,omitempty"`
	Available bool             `json:"update_available"`
	Remote    bool             `json:"remote_update"`
	Install   *HostUpdateSteps `json:"install,omitempty"`
}

// remoteUpdateSince is the first release a paired Mac can update.
const remoteUpdateSince = "1.21.0"

// atLeast compares release versions such as "1.21.0" or "v1.21.0".
func atLeast(version, min string) bool {
	parse := func(v string) (out [3]int, ok bool) {
		parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
		if len(parts) != 3 {
			return out, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	a, okA := parse(version)
	b, okB := parse(min)
	if !okA || !okB {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}

// plainText keeps what a host says printable, for this Mac's terminal and
// dialogs.
func plainText(s string) string {
	s = strings.Map(func(r rune) rune {
		// Control characters, and the marks that reorder text around them.
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	if len(s) > 300 {
		cut := 300
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// HostUpdateSteps is the host's install in flight.
type HostUpdateSteps struct {
	Step     string  `json:"step"`
	Fraction float64 `json:"fraction"`
}

// hostVersion accepts only version strings, so a host's answer never puts
// markup into this Mac's menu or dashboard.
var hostVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// installSteps are the steps a host's install reports, and "updating" while
// this Mac waits on an install it asked for.
var installSteps = map[string]bool{"downloading": true, "checking": true, "installing": true, "restarting": true, "updating": true}

func (u *HostUpdate) sanitize() {
	if !hostVersion.MatchString(u.Current) {
		u.Current = ""
	}
	u.Remote = u.Remote && u.Current != ""
	if !hostVersion.MatchString(u.Latest) {
		u.Latest, u.Available = "", false
	}
	if u.Install != nil && !installSteps[u.Install.Step] {
		u.Install = nil
	}
	if u.Install != nil {
		u.Install.Fraction = min(max(u.Install.Fraction, 0), 1)
	}
}

// HostUpdate asks the paired host which Switcher it runs and whether an
// update is out. Action "check" has it check for one first; "install" has
// it install the newest release and restart, which ends with the host
// unreachable for a moment. It works while this Mac works without the host
// too: an update may be what the host needs.
func (c *Client) HostUpdate(ctx context.Context, action string) (HostUpdate, error) {
	host := c.Status().HostName
	call := func(method, path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, "https://switcher-host"+path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.send(req, true)
		if err == nil && resp.StatusCode != http.StatusOK {
			var answer struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer)
			resp.Body.Close()
			if answer.Error = plainText(answer.Error); answer.Error == "" {
				answer.Error = fmt.Sprintf("the host answered %d", resp.StatusCode)
			}
			return nil, &hostError{resp.StatusCode, answer.Error}
		}
		return resp, err
	}
	// A host older than remoteUpdateSince keeps its update routes from
	// paired devices: it shows its version, to be updated on it once.
	older := func(err error) (HostUpdate, error) {
		var he *hostError
		if errors.As(err, &he) && he.status == http.StatusNotFound {
			u := HostUpdate{Host: host}
			c.mu.Lock()
			u.Current, _ = c.hostState["version"].(string)
			if update, ok := c.hostState["update"].(map[string]any); ok {
				u.Latest, _ = update["latest"].(string)
				u.Available, _ = update["update_available"].(bool)
			}
			c.mu.Unlock()
			u.sanitize()
			return u, nil
		}
		return HostUpdate{Host: host}, err
	}
	switch action {
	case "check":
		resp, err := call(http.MethodPost, "/api/update/check")
		if err != nil {
			return older(err)
		}
		resp.Body.Close()
	case "install":
		if !c.hostInstalling.CompareAndSwap(false, true) {
			return HostUpdate{Host: host}, errors.New(host + " is already updating")
		}
		defer c.hostInstalling.Store(false)
		resp, err := call(http.MethodPost, "/api/update")
		if err != nil {
			// The host restarts into the new release, which may cut this
			// request off; anything else is a real failure.
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !strings.Contains(err.Error(), "connection reset") {
				return HostUpdate{Host: host}, err
			}
		} else {
			resp.Body.Close()
		}
		return HostUpdate{Host: host, Install: &HostUpdateSteps{Step: "restarting", Fraction: 1}}, nil
	case "":
	default:
		return HostUpdate{Host: host}, fmt.Errorf("unknown host update action %q", action)
	}
	resp, err := call(http.MethodGet, "/api/update")
	if err != nil {
		return older(err)
	}
	defer resp.Body.Close()
	var u HostUpdate
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&u); err != nil {
		return HostUpdate{Host: host}, fmt.Errorf("read the host's update state: %w", err)
	}
	u.Host, u.Remote = host, true
	c.markInstalling(&u)
	u.sanitize()
	return u, nil
}

// markInstalling shows an install this Mac is waiting on, which the host's
// own state reports only on its update route.
func (c *Client) markInstalling(u *HostUpdate) {
	if u.Install == nil && c.hostInstalling.Load() {
		u.Install = &HostUpdateSteps{Step: "updating"}
	}
}

// SystemLoad asks the host how busy it is, for this Mac's load card while
// it uses the host's accounts. The reading is kept to numbers in range and
// named after the host as paired here; the host's own strings are not shown.
// A host that does not answer, or an older one without load readings, gives
// a view that says so.
func (c *Client) SystemLoad(ctx context.Context) sysload.View {
	view := sysload.View{Machine: c.Status().HostName, Remote: true}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/system", nil)
	resp, err := c.do(req)
	if err != nil {
		view.Reason = "unreachable"
		return view
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		view.Reason = "update"
		return view
	case resp.StatusCode != http.StatusOK:
		view.Reason = "unreachable"
		return view
	}
	var got sysload.View
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&got) != nil {
		view.Reason = "unreachable"
		return view
	}
	reason := got.Reason
	got.Sanitize()
	got.Machine, got.Remote = view.Machine, true
	if !got.Available && reason == "unsupported" {
		got.Reason = reason
	}
	return got
}

// SystemApps asks the host what is using it, for this computer's load page
// while it uses the host's accounts. Like SystemLoad, the answer is kept to
// numbers in range and short plain names, named after the host as paired.
func (c *Client) SystemApps(ctx context.Context) sysload.AppsView {
	view := sysload.AppsView{View: sysload.View{Machine: c.Status().HostName, Remote: true}}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/system/apps", nil)
	resp, err := c.do(req)
	if err != nil {
		view.Reason = "unreachable"
		return view
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		view.Reason = "update"
		return view
	case resp.StatusCode != http.StatusOK:
		view.Reason = "unreachable"
		return view
	}
	var got sysload.AppsView
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got) != nil {
		view.Reason = "unreachable"
		return view
	}
	reason := got.Reason
	got.Sanitize()
	got.Machine, got.Remote = view.Machine, true
	if !got.Available && reason == "unsupported" {
		got.Reason = reason
	}
	if got.Apps == nil {
		got.Apps = []sysload.App{}
	}
	return got
}

// hostError is the host's answer to a request it refused.
type hostError struct {
	status  int
	message string
}

func (e *hostError) Error() string { return e.message }

// Inference sends a Claude request to the host. It implements the Desktop
// relay's remote hook.
func (c *Client) Inference(ctx context.Context, account string, r *http.Request, body []byte) (*http.Response, bool, error) {
	if !c.Connected() {
		return nil, false, nil
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, "https://switcher-host/remote/anthropic"+r.URL.Path, bytes.NewReader(body))
	if err != nil {
		return nil, true, err
	}
	req.URL.RawQuery = r.URL.RawQuery
	req.Header = r.Header.Clone()
	// The host sends its own account's credential; this Mac's login stays here.
	for _, key := range []string{"Authorization", "X-Api-Key", "Cookie", "Proxy-Authorization", "Proxy-Connection", "Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		req.Header.Del(key)
	}
	req.Header.Set(AccountHeader, account)
	resp, err := c.do(req)
	if err != nil {
		return nil, true, errors.New("Switcher could not reach the Switcher host this Mac is connected to")
	}
	if resp.Header.Get(rejectedHeader) != "" {
		resp.Body.Close()
		return nil, true, errors.New("the Switcher host no longer accepts this Mac; pair again in Switcher")
	}
	// Claude would follow a redirect and send its conversation, and what it
	// signs in with, wherever the host says.
	if resp.StatusCode/100 == 3 {
		resp.Body.Close()
		return nil, true, errors.New("the Switcher host answered with a redirect, which Switcher does not follow")
	}
	for _, name := range []string{"Set-Cookie", "Set-Cookie2", "Location", "Content-Location", "Refresh"} {
		resp.Header.Del(name)
	}
	return resp, true, nil
}

// forwardedPaths go to the host while connected; everything else, including
// this Mac's settings, CLI setup and usage logs, stays local. So does
// waiting for /api/state to change: this Mac's state merges its own settings
// into the host's, so this Switcher watches it itself.
var forwardedPaths = []string{"/api/accounts/", "/api/usage/refresh", "/api/providers/", "/v0/management/",
	"/codex/", "/claude/", "/grok/", "/opencode/", "/antigravity/", "/gemini/", "/copilot/",
	// The accounts' quota history is the host's: it holds the accounts.
	"/api/insights/limits"}

var antigravityLocalMethods = map[string]string{
	"/api/antigravity/local":         http.MethodGet,
	"/api/antigravity/local/enable":  http.MethodPost,
	"/api/antigravity/local/disable": http.MethodPost,
	"/api/antigravity/local/dismiss": http.MethodPost,
	"/api/antigravity/local/mode":    http.MethodPost,
	"/api/antigravity/local/sync":    http.MethodPost,
}

func forwarded(path string) bool {
	for _, prefix := range forwardedPaths {
		if path == prefix || strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// LocalState supplies this Mac's own fields of /api/state: version, update,
// Desktop relay, hub address and display preferences.
type LocalState func(r *http.Request) map[string]any

// localStateKeys stay this Mac's own in the merged /api/state.
var localStateKeys = []string{"version", "update", "desktop_relay", "hub_url", "hub_management_key",
	"menu_usage_bars", "antigravity_other_models", "reset_notifications", "compact_accounts", "merge_accounts", "auto_switch", "awake",
	"platform", "handed_back", "autostart"}

// Middleware sends account and provider traffic to the host while connected.
func (c *Client) Middleware(local LocalState, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.Connected() {
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case r.URL.Path == "/api/state" && r.Method == http.MethodGet:
			c.serveState(w, r, local)
		case r.URL.Path == "/api/login/import":
			writeError(w, http.StatusConflict, "importing a CLI login stays on "+c.Status().HostName)
		case r.URL.Path == "/api/login" && r.Method == http.MethodPost:
			c.serveLoginStart(w, r)
		case strings.HasPrefix(r.URL.Path, "/api/login/") && r.Method == http.MethodGet:
			c.serveLoginPoll(w, r, strings.TrimPrefix(r.URL.Path, "/api/login/"))
		case r.URL.Path == "/api/accounts" && r.Method == http.MethodPost:
			c.serveAddKey(w, r)
		case strings.HasPrefix(r.URL.Path, "/api/login"):
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		case antigravityLocalMethods[r.URL.Path] != "":
			if r.Method != antigravityLocalMethods[r.URL.Path] {
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			c.serveAntigravityLocal(w, r)
		case forwarded(r.URL.Path):
			if strings.HasPrefix(r.URL.Path, "/v0/management/") && !c.localManagementKey(r) {
				writeError(w, http.StatusUnauthorized, "management key required")
				return
			}
			c.proxy(w, r)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (c *Client) localManagementKey(r *http.Request) bool {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		got = r.Header.Get("X-Management-Key")
	}
	return c.managementKey != "" && subtle.ConstantTimeCompare([]byte(got), []byte(c.managementKey)) == 1
}

// ownCredentials are this Mac's, never the host's to see: the device token
// and its proofs, the management key, the
// browser session and the CLIs' own logins. The host answers with its own
// accounts and never reads them.
var ownCredentials = []string{"Authorization", "X-Api-Key", "Api-Key", "X-Goog-Api-Key", "ChatGPT-Account-Id",
	"X-Management-Key", "Cookie", "X-Switcher-CSRF", "X-Switcher-Proof"}

func (c *Client) proxy(w http.ResponseWriter, r *http.Request) {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "https", "switcher-host"
			for _, name := range ownCredentials {
				pr.Out.Header.Del(name)
			}
		},
		Transport: roundTripFunc(c.do),
		ModifyResponse: func(resp *http.Response) error {
			// A host has no reason to redirect. Followed by the dashboard,
			// the CLI or a provider's own CLI, a redirect would repeat the
			// request, with this Mac's credentials, wherever the host says:
			// at this Switcher's own controls, or on another site.
			if resp.StatusCode/100 == 3 {
				return errHostRedirect
			}
			inertAnswer(resp.Header)
			return nil
		},
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			switch {
			case errors.Is(err, errHostRedirect):
				writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" answered with a redirect, which Switcher does not follow")
			case req.Context().Err() == nil:
				writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" is unreachable")
			}
		},
	}
	rp.ServeHTTP(w, r)
}

// hexToken reports whether s is n lowercase hexadecimal digits, the form of
// the ids and tokens a host hands out.
func hexToken(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// errHostRedirect refuses a redirect from the host.
var errHostRedirect = errors.New("the Switcher host answered with a redirect")

// inertAnswer makes a host's answer plain data before this Switcher passes
// it on under its own address, where the dashboard lives. The host is another
// computer: nothing it sends may run as a page or a script here, set a
// cookie, or send the browser elsewhere. API clients and the CLIs read the
// body as before.
func inertAnswer(h http.Header) {
	for _, name := range []string{"Set-Cookie", "Set-Cookie2", "Clear-Site-Data", "Refresh", "Location", "Content-Location", "Link", "Service-Worker-Allowed",
		// The host does not name a file to save its answer as.
		"Content-Disposition",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Allow-Headers",
		"Access-Control-Allow-Methods", "Access-Control-Expose-Headers", "Content-Security-Policy-Report-Only"} {
		h.Del(name)
	}
	// Exactly one content type, and a data type: a browser takes the last
	// of several, and guesses when there is none.
	if kinds := h.Values("Content-Type"); len(kinds) != 1 || !dataType(kinds[0]) {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", "attachment")
	}
	// Opened as a page all the same, it is a sandboxed document that loads
	// and runs nothing; with nosniff no script tag takes it either.
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
}

// dataType reports whether a content type is one the API and the providers
// answer with, none of which a browser renders or runs.
func dataType(contentType string) bool {
	kind, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch kind {
	case "application/json", "application/x-ndjson", "application/octet-stream", "text/event-stream", "text/plain":
		return true
	}
	return strings.HasPrefix(kind, "application/") && strings.HasSuffix(kind, "+json")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// serveState shows the host's accounts with this Mac's own settings. While the
// host is unreachable the last host state is shown with a warning.
func (c *Client) serveState(w http.ResponseWriter, r *http.Request, local LocalState) {
	writeJSONResponse(w, http.StatusOK, c.State(r, local, true))
}

// readHostState asks the host for its state and keeps it for State. On a
// failure it answers the last state read, and false.
func (c *Client) readHostState(ctx context.Context) (map[string]any, bool) {
	c.mu.Lock()
	pairing := c.cfg
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/state", nil)
	var state map[string]any
	resp, err := c.do(req)
	if err == nil {
		switch {
		case resp.StatusCode == http.StatusOK:
			err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&state)
		case resp.Header.Get(rejectedHeader) != "":
			err = errors.New("the host no longer accepts this Mac; pair again")
		default:
			err = fmt.Errorf("the host answered %d", resp.StatusCode)
		}
		resp.Body.Close()
		if err != nil {
			c.note(err)
		}
	}
	if err == nil {
		sanitizeHostState(state)
	}
	c.mu.Lock()
	if c.cfg != pairing {
		// Paired with another host meanwhile: this answer is not its.
		state = c.hostState
		c.mu.Unlock()
		return state, false
	}
	if err == nil {
		c.hostState = state
	} else {
		state = c.hostState
	}
	c.hostRead = err == nil
	c.mu.Unlock()
	if err == nil {
		go c.refreshAddresses()
	}
	return state, err == nil
}

// State is /api/state as this Switcher shows it while it uses its host: the
// host's accounts with this Mac's own settings. With read false it reuses the
// host state read last, for a watcher the host itself tells about changes;
// it still asks the host when it has read nothing yet.
func (c *Client) State(r *http.Request, local LocalState, read bool) map[string]any {
	c.mu.Lock()
	state, ok := c.hostState, c.hostRead
	failing := !c.failingSince.IsZero()
	c.mu.Unlock()
	switch {
	case read && failing:
		// A host that is not answering would hold every screen for seconds:
		// show what it said last at once, and ask it again meanwhile.
		if c.hostReading.CompareAndSwap(false, true) {
			go func() {
				defer c.hostReading.Store(false)
				c.readHostState(context.WithoutCancel(r.Context()))
			}()
		}
	case read || state == nil:
		state, ok = c.readHostState(r.Context())
	}
	if state == nil {
		state = map[string]any{"accounts": []any{}, "active": map[string]any{}}
	}
	merged := make(map[string]any, len(state)+4)
	for k, v := range state {
		merged[k] = v
	}
	// The host's own version and update, before this Mac's replace them,
	// so the menus can offer to update the host.
	hostUpdate := HostUpdate{Host: c.Status().HostName}
	hostUpdate.Current, _ = state["version"].(string)
	if u, ok := state["update"].(map[string]any); ok {
		hostUpdate.Latest, _ = u["latest"].(string)
		hostUpdate.Available, _ = u["update_available"].(bool)
		if p, ok := u["install"].(map[string]any); ok {
			step, _ := p["step"].(string)
			fraction, _ := p["fraction"].(float64)
			hostUpdate.Install = &HostUpdateSteps{Step: step, Fraction: fraction}
		}
	}
	hostUpdate.Remote = atLeast(hostUpdate.Current, remoteUpdateSince)
	c.markInstalling(&hostUpdate)
	hostUpdate.sanitize()

	mine := local(r)
	for _, k := range localStateKeys {
		if v, ok := mine[k]; ok {
			merged[k] = v
		} else {
			delete(merged, k)
		}
	}
	status := c.Status()
	merged["remote"] = map[string]any{"role": "client", "host": status.HostName, "address": status.Address, "connected": ok, "error": status.Error,
		"host_update": hostUpdate}
	return merged
}

// ErrHostCannotWait means the host is a Switcher from before it could say
// when its accounts change; this Switcher then reads its state now and then.
var ErrHostCannotWait = errors.New("the host cannot say when its accounts change")

// WaitHostChange waits until the host's state differs from since, the etag
// it answered last ("" for none), or until the host's own limit of about 25
// seconds, and answers the host's etag. A wait says nothing about routing to
// the host, so it marks the host neither reachable nor unreachable; reading
// its state does that.
func (c *Client) WaitHostChange(ctx context.Context, since string) (string, bool, error) {
	if !c.Connected() {
		return "", false, errors.New("this Switcher does not use a host")
	}
	// A host that never answers cannot hold the wait forever.
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/state/changes?since="+url.QueryEscape(since), nil)
	if err != nil {
		return "", false, err
	}
	resp, err := c.send(req, true)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", false, ErrHostCannotWait
	case resp.StatusCode != http.StatusOK:
		return "", false, fmt.Errorf("the host answered %d", resp.StatusCode)
	}
	var answer struct {
		ETag    string `json:"etag"`
		Changed bool   `json:"changed"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&answer) != nil || answer.ETag == "" || len(answer.ETag) > 128 {
		return "", false, errors.New("the host sent an invalid answer")
	}
	return answer.ETag, answer.Changed, nil
}

// sanitizeHostState runs once, before the host's state is shared with other
// requests. The host's own Claude Code login does not apply here: this Mac
// uses the host's selected account, like any other provider. This Mac's
// dashboard and menu put account and provider ids into markup and request
// paths, so only ids shaped like the ones Switcher generates are kept.
func sanitizeHostState(state map[string]any) {
	// Every text the host sends, such as an account's e-mail, plan or the
	// reason it is unhealthy, is shown in the dashboard, the menus and the
	// terminal: none of it carries control characters.
	plainStrings(state, 0)
	accounts, _ := state["accounts"].([]any)
	kept := make([]any, 0, len(accounts))
	for _, a := range accounts {
		if account, ok := a.(map[string]any); ok && sanitizeHostAccount(account) {
			kept = append(kept, account)
		}
	}
	state["accounts"] = kept
	for _, key := range []string{"order", "hidden"} {
		if list, ok := state[key].([]any); ok {
			ids := make([]any, 0, len(list))
			for _, id := range list {
				if validID(id) {
					ids = append(ids, id)
				}
			}
			state[key] = ids
		} else {
			delete(state, key)
		}
	}
	active, _ := state["active"].(map[string]any)
	selected := map[string]any{}
	for provider, id := range active {
		if validID(provider) && validID(id) {
			selected[provider] = id
		}
	}
	state["active"] = selected
	sanitizeAntigravityLocalMap(state, "antigravity_local")
	if rawCount, has := state["antigravity_oauth_count"]; has {
		if n, ok := rawCount.(float64); ok && n >= 0 && n == float64(int64(n)) && n <= 10000 {
			state["antigravity_oauth_count"] = int(n)
		} else {
			delete(state, "antigravity_oauth_count")
		}
	}
	delete(state, "claude_code")
}

func sanitizeAntigravityLocalMap(parent map[string]any, key string) {
	rawAG, has := parent[key]
	if !has {
		return
	}
	ag, ok := rawAG.(map[string]any)
	if !ok {
		delete(parent, key)
		return
	}
	clean := map[string]any{"mode": "local"}
	if m, _ := ag["mode"].(string); m == "oauth" {
		clean["mode"] = "oauth"
	}
	for _, bk := range []string{"enabled", "agy_installed", "hook_installed", "existing_statusline", "has_quota", "syncing"} {
		if v, ok := ag[bk].(bool); ok {
			clean[bk] = v
		}
	}
	for _, sk := range []string{"detected_email", "dismissed_email"} {
		if v, ok := ag[sk].(string); ok {
			clean[sk] = truncateRunes(plainLong(v), 254)
		}
	}
	if v, ok := ag["updated_at"].(float64); ok && v >= 0 {
		clean["updated_at"] = int64(v)
	}
	parent[key] = clean
}

func truncateRunes(s string, maxRunes int) string {
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && addr.Unmap().IsLoopback()
}

func (c *Client) serveAntigravityLocal(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRemote(r.RemoteAddr) {
		writeError(w, http.StatusForbidden, "only local requests may view or change Antigravity mode")
		return
	}
	const maxReqBytes = 8 << 10
	body, err := io.ReadAll(io.LimitReader(r.Body, maxReqBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read request body")
		return
	}
	if len(body) > maxReqBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "https://switcher-host"+r.URL.Path, bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := c.do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" answered with a redirect, which Switcher does not follow")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not read host response")
		return
	}
	if resp.StatusCode == http.StatusNotFound {
		writeError(w, http.StatusConflict, "update "+c.Status().HostName+" to manage Antigravity local mode from paired computers")
		return
	}
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		if resp.StatusCode >= 400 && resp.StatusCode < 600 {
			writeError(w, resp.StatusCode, "the Switcher host rejected that request")
			return
		}
		writeError(w, http.StatusBadGateway, "the Switcher host returned an invalid response")
		return
	}
	statusCode := resp.StatusCode
	if statusCode != http.StatusOK && (statusCode < 400 || statusCode > 599) {
		statusCode = http.StatusBadGateway
	}
	out := map[string]any{}
	if v, ok := parsed["status"].(string); ok {
		out["status"] = truncateRunes(plainLong(v), 64)
	} else if _, ok := parsed["status"].(map[string]any); ok {
		out["status"] = plainStrings(parsed["status"], 0)
		sanitizeAntigravityLocalMap(out, "status")
	}
	if _, ok := parsed["antigravity_local"].(map[string]any); ok {
		out["antigravity_local"] = plainStrings(parsed["antigravity_local"], 0)
		sanitizeAntigravityLocalMap(out, "antigravity_local")
	}
	if n, ok := parsed["oauth_accounts"].(float64); ok && n >= 0 && n == float64(int64(n)) && n <= 10000 {
		out["oauth_accounts"] = int(n)
	}
	if v, ok := parsed["existing_statusline"].(bool); ok {
		out["existing_statusline"] = v
	}
	if v, ok := parsed["updated"].(bool); ok {
		out["updated"] = v
	}
	if v, ok := parsed["message"].(string); ok {
		out["message"] = truncateRunes(plainLong(v), 512)
	}
	if v, ok := parsed["error"].(string); ok {
		out["error"] = truncateRunes(plainLong(v), 512)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(out)
}

// plainStrings removes control characters from every string in a decoded
// JSON value, in place.
func plainStrings(v any, depth int) any {
	if depth > 32 {
		return nil
	}
	switch value := v.(type) {
	case string:
		return plainLong(value)
	case map[string]any:
		for key, item := range value {
			if clean := plainLong(key); clean != key {
				delete(value, key)
				continue
			}
			value[key] = plainStrings(item, depth+1)
		}
	case []any:
		for i, item := range value {
			value[i] = plainStrings(item, depth+1)
		}
	}
	return v
}

// plainLong is plainText without its length limit, for text of any length.
func plainLong(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}

// sanitizeLimit keeps an account's usage limit only as what a limit can be:
// a whole share from 1 to 95, with at_limit a plain true. Anything else
// from a host is dropped, so no screen ever prints it.
func sanitizeLimit(account map[string]any) {
	limit, ok := account["usage_limit"].(float64)
	if !ok || limit != math.Trunc(limit) || limit < 1 || limit > 95 {
		delete(account, "usage_limit")
		delete(account, "at_limit")
		return
	}
	if at, ok := account["at_limit"].(bool); !ok || !at {
		delete(account, "at_limit")
	}
}

// sanitizeEnding keeps an account's end date only as a day (YYYY-MM-DD),
// ending only as a plain true beside it, and paid_through only as a whole
// unix time: anything else from a host is dropped.
func sanitizeEnding(account map[string]any) {
	day, ok := account["end_date"].(string)
	if _, err := time.Parse(time.DateOnly, day); !ok || err != nil {
		delete(account, "end_date")
		delete(account, "ending")
	} else if ending, ok := account["ending"].(bool); !ok || !ending {
		delete(account, "ending")
	}
	if paid, ok := account["paid_through"].(float64); !ok || paid != math.Trunc(paid) || paid < 946684800 || paid > 7258118400 {
		delete(account, "paid_through")
	}
}

// validID accepts only the identifiers Switcher itself generates.
func validID(v any) bool {
	id, ok := v.(string)
	if !ok || id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// HostAccount reports the provider of one of the host's accounts, from the
// last host state this Mac saw.
func (c *Client) HostAccount(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	accounts, _ := c.hostState["accounts"].([]any)
	for _, a := range accounts {
		if account, ok := a.(map[string]any); ok && account["id"] == id {
			provider, _ := account["provider"].(string)
			return provider, true
		}
	}
	return "", false
}

// refreshAddresses learns the host's current addresses, at most every two
// minutes, so a host that later joins Tailscale or changes its LAN address
// stays reachable without pairing again.
func (c *Client) refreshAddresses() {
	c.mu.Lock()
	if !c.usingHostLocked() || time.Since(c.refreshedAt) < 2*time.Minute {
		c.mu.Unlock()
		return
	}
	c.refreshedAt = time.Now()
	pairing := c.cfg
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/remote/hello", nil)
	resp, err := c.do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var h hello
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&h) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg != pairing {
		return // disconnected or paired elsewhere meanwhile
	}
	var merged []string
	seen := map[string]bool{}
	for _, a := range append(h.Addresses, c.cfg.Addresses...) {
		if plainHost(a) && !seen[a] && len(merged) < 12 {
			seen[a] = true
			merged = append(merged, a)
		}
	}
	updated := *c.cfg
	updated.Addresses = merged
	if name := plainText(h.Name); name != "" {
		updated.HostName = name
	}
	if strings.Join(updated.Addresses, ",") == strings.Join(c.cfg.Addresses, ",") && updated.HostName == c.cfg.HostName {
		return
	}
	if writeJSON(c.path(), &updated) == nil {
		c.cfg = &updated
	}
}

func isNotExist(err error) bool { return os.IsNotExist(err) || errors.Is(err, os.ErrNotExist) }
