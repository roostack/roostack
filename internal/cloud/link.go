package cloud

import (
	"cmp"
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
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
)

// PollEvery is how often the lab asks about a link being made (a
// variable, so tests can make it short).
var PollEvery = 3 * time.Second

// How often the lab checks in once linked (SPEC.md §6.6).
const (
	checkEvery = 24 * time.Hour
	// watchEvery is how often it checks in while Cloud has something of
	// it on hold (a name waiting for approval, a suspension), so the
	// Owner hears soon when it's decided or lifted.
	watchEvery = time.Hour
	// retryEvery is how soon a check that couldn't reach Cloud is tried
	// again.
	retryEvery = time.Hour
	// keepRequests is how many requests the log keeps.
	keepRequests = 200
)

// Dir is where the controller keeps its link to Cloud: in Roostack's
// state, so it's backed up with it.
func Dir(stateDir string) string { return filepath.Join(stateDir, "cloud") }

// Service is the controller's link to Roostack Cloud.
type Service struct {
	// WireGuard makes the relay's interface (nil: no relay).
	WireGuard WireGuardAgent
	// LookupTXT reads a name's TXT records for checking a claimed name
	// (tests replace it; nil asks the zone's own name servers).
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	// suffix is Cloud's name suffix as it last said, and when (NameSuffix);
	// suffixFailed when asking last failed.
	suffix                 string
	suffixAt, suffixFailed time.Time
	dir                    string
	cfg                    config.Cloud
	version                string
	labName                func() string
	log                    *slog.Logger
	client                 *client
	now                    func() time.Time

	mu sync.Mutex
	// publicMu takes telling Cloud about public addresses in turn
	// (public.go), so an older answer never lands after a newer one.
	publicMu sync.Mutex
	st       linkState
	// relayMu takes turns at changing the relay (its WireGuard and its
	// state), so a refresh never undoes a newer Relay or StopRelay.
	relayMu sync.Mutex
	cert    *tls.Certificate
	pending *pending
	// startErr is why the last attempt to start linking failed;
	// addrErr why the roost.ac name asked for couldn't be set up.
	startErr, addrErr string
	// triedName is the roost.ac name an attempt that didn't link asked
	// for (failed, expired, or cancelled here or in Cloud).
	triedName string
	// registryNews is called with what Cloud says of the registry
	// (news.go).
	registryNews func(serial int64)

	// UseName makes a claimed roost.ac name the lab's address (it saves
	// it and restarts Roostack); called when a link asked for a name.
	UseName func(ctx context.Context, claim cloudapi.NameClaim) error
	// OldAddress is the lab's previous address while it still works
	// (config.Lab.OldAddress; "" for none): an earlier roost.ac name Cloud
	// keeps is released once it isn't (Kept). Nil: none.
	OldAddress func() string
	// RecoveryKey reads the lab's recovery key, for its recovery identity
	// (recovery.go); "" or nil while there's none.
	RecoveryKey func() (string, error)
	// Dropped is called when the lab loses its roost.ac address with the
	// link (unlinked, here or in Cloud): the lab goes back to having no
	// address.
	Dropped func(ctx context.Context)
	// Unrelayed is called when the lab loses Roostack Cloud's relay with
	// the link (unlinked, here or in Cloud): the lab's settings turn the
	// relay off, so nothing asks Cloud for it again (SPEC.md §10.5).
	Unrelayed func(ctx context.Context)
	// EdgesChanged is called when Cloud's answer changes the relay's edges
	// (an edge rebuilt with a new address and key, added or gone), once
	// the relay's WireGuard dials them: the lab applies again, so Caddy
	// and the firewall know the new edges' relay addresses.
	EdgesChanged func()
	// RelayServers are the lab's other servers that serve public names
	// themselves, each with its own tunnel to the relay (SPEC.md §10.5):
	// sent with every relay request, so the edges pass each one's names to
	// it. Nil: none. When Cloud gives them other addresses, the lab
	// applies again (EdgesChanged), so each server's tunnel has its own.
	RelayServers func(ctx context.Context) []cloudapi.RelayServer
	// VPNRelayed says whether the edges should carry the lab's VPN
	// (RelayRequest.VPN): it's on, and devices connect to the controller
	// at home (SPEC.md §10.11). Nil: never. Each relay request asks
	// according to it, and the regular refresh asks again when it changes.
	VPNRelayed func() bool
	// RelayPausedChanged is called when Cloud's answer says the lab's
	// account paused public access at the relay's edges from Cloud's
	// website (true), or lifted the pause there (false).
	RelayPausedChanged func(paused bool)
	// Report is what the lab tells Cloud after each check-in (its own
	// email recipients, its servers' last backups to Cloud; report.go);
	// nil: nothing.
	Report func(ctx context.Context) (cloudapi.LabReport, error)
	// Public is what serves each of the lab's public addresses that come
	// through its roost.ac name or the relay (public.go); nil: nothing.
	Public func() []cloudapi.PublicHost
	// PublicChanged is called when Cloud's answer changes which of them it
	// carries: the lab applies again, keeping private what it won't.
	PublicChanged func()
}

// linkState is what's kept in link.json.
type linkState struct {
	Linked bool `json:"linked"`
	cloudapi.LabInfo
	// Name is the roost.ac name asked for when linking; Address the full
	// name once claimed, while it's the lab's address.
	Name        string    `json:"name,omitempty"`
	Address     string    `json:"address,omitempty"`
	Since       time.Time `json:"since,omitzero"`
	LastContact time.Time `json:"last_contact,omitzero"`
	// LastTry and LastError: the last check, when it didn't reach Cloud.
	LastTry   time.Time `json:"last_try,omitzero"`
	LastError string    `json:"last_error,omitempty"`
	// Refused is Cloud's message when the last check reached it and it
	// refused (e.g. the account is suspended): the link is kept.
	Refused string `json:"refused,omitempty"`
	// Relay is Roostack Cloud's relay for the lab, when it's on.
	Relay *relayState `json:"relay,omitempty"`
	// Forgotten is when Cloud stopped accepting the lab's certificate,
	// and the lab forgot the link (shown until it's linked again or the
	// Owner dismisses it).
	Forgotten time.Time `json:"forgotten,omitzero"`
	// ForgottenAccount is the account it was linked to.
	ForgottenAccount string `json:"forgotten_account,omitempty"`
	// RecoveryIdentity is the public key Cloud was last told (recovery.go).
	RecoveryIdentity []byte `json:"recovery_identity,omitempty"`
	// Reported is when the lab last told Cloud its report (report.go);
	// zero if it never has, or Cloud is from before reports.
	Reported time.Time `json:"reported,omitzero"`
	// Storage is Cloud backup's space as Cloud last said (storage.go):
	// asked at each check-in, so pages show it without asking Cloud.
	Storage *cloudapi.StorageUsage `json:"storage,omitempty"`
	// Kept is the lab's earlier roost.ac name, which Cloud keeps working
	// after a claim (NameRequest.KeepEarlier) while the lab's old address
	// is in use; released at a check-in once it isn't (OldAddress).
	// GiveBack is a name claimed that the lab couldn't use and couldn't
	// give back at once (Cloud not reached): given back at a check-in, so
	// the kept earlier name is the lab's again (SPEC.md §6.6).
	Kept     *cloudapi.KeptName `json:"kept,omitempty"`
	GiveBack string             `json:"give_back,omitempty"`
	// Public is what the lab last told Cloud about what serves its
	// public addresses (public.go).
	Public *publicState `json:"public,omitempty"`
}

// onHold says Cloud has something of the lab on hold: a name waiting for
// approval, or the account or a name suspended (watchEvery).
func (st linkState) onHold() bool {
	if st.Suspended != "" || st.Relay != nil && st.Relay.Relay.Suspended != "" {
		return true
	}
	for _, n := range st.Names {
		// What serves an address can stay unapproved for good: the
		// daily check-in will hear of an approval.
		if n.State != cloudapi.NameRefused && !policyState(n.State) {
			return true
		}
	}
	return false
}

// pending is a link being made: only in memory (a restart forgets it;
// it expires in minutes anyway).
type pending struct {
	key     *ecdsa.PrivateKey
	name    string
	started cloudapi.LinkStarted
	cancel  context.CancelFunc
	err     string
}

// New loads the controller's link from stateDir. It makes no request.
func New(stateDir string, cfg config.Cloud, version string, labName func() string, log *slog.Logger) (*Service, error) {
	s := &Service{dir: Dir(stateDir), cfg: cfg, version: version, labName: labName, log: log, now: time.Now}
	c, err := newClient(cfg, s.currentCert)
	if err != nil {
		return nil, err
	}
	c.log = s.record
	s.client = c
	data, err := os.ReadFile(s.file("link.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &s.st); err != nil {
			return nil, fmt.Errorf("%s: %w", s.file("link.json"), err)
		}
	}
	if s.st.Linked {
		cert, err := tls.LoadX509KeyPair(s.file("lab.crt"), s.file("lab.key"))
		if err != nil {
			// Without its certificate the lab can't prove who it is: it
			// has to be linked again.
			log.Error("Roostack Cloud: the lab's certificate can't be read; it needs linking again", "err", err)
			s.forget()
		} else {
			s.cert = &cert
		}
	}
	return s, nil
}

func (s *Service) file(name string) string { return filepath.Join(s.dir, name) }

func (s *Service) currentCert() *tls.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cert
}

// Status is the link as the UI shows it.
type Status struct {
	Linked bool
	cloudapi.LabInfo
	Name, Address      string
	AddressError       string
	Since, LastContact time.Time
	LastTry            time.Time
	LastError          string
	Refused            string
	Forgotten          time.Time
	ForgottenAccount   string
	// Reported is when the lab last told Cloud its report.
	Reported time.Time
	// Storage is Cloud backup's space as Cloud last said (nil: not
	// asked yet; a zero quota: the lab may not use it).
	Storage              *cloudapi.StorageUsage
	CertFingerprint      string
	CertIssued, CertEnds time.Time
	// Waiting is a link being made; StartError why the last one didn't
	// start. TriedName is the roost.ac name the last attempt asked for,
	// if it didn't link, so the address step can offer it again.
	Waiting    *Waiting
	StartError string
	TriedName  string
	// Dir is where the link is kept; URL is Cloud's address.
	Dir, URL string
}

// Waiting is a link waiting to be confirmed in Cloud.
type Waiting struct {
	Code, OpenURL, Name string
	Expires             time.Time
	// Error is why asking about it failed, if it did.
	Error string
}

// Status reports the link.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Linked: s.st.Linked, LabInfo: s.st.LabInfo, Name: s.st.Name, Address: s.st.Address,
		AddressError: s.addrErr, Since: s.st.Since,
		LastContact: s.st.LastContact, LastTry: s.st.LastTry, LastError: s.st.LastError,
		Refused: s.st.Refused, Reported: s.st.Reported,
		Forgotten: s.st.Forgotten, ForgottenAccount: s.st.ForgottenAccount,
		StartError: s.startErr, TriedName: s.triedName, Dir: s.dir, URL: s.cfg.Address()}
	if u := s.st.Storage; u != nil {
		c := *u
		c.Servers = slices.Clone(u.Servers)
		st.Storage = &c
	}
	if s.cert != nil && s.cert.Leaf != nil {
		sum := sha256.Sum256(s.cert.Leaf.Raw)
		st.CertFingerprint = strings.ToUpper(hex.EncodeToString(sum[:8]))
		st.CertIssued, st.CertEnds = s.cert.Leaf.NotBefore, s.cert.Leaf.NotAfter
	}
	if p := s.pending; p != nil {
		st.Waiting = &Waiting{Code: p.started.Code, OpenURL: p.started.OpenURL, Name: p.name,
			Expires: p.started.Expires, Error: p.err}
	}
	return st
}

// NameSuffix is the suffix Cloud's names have (roost.ac, or a test
// Cloud's own), asked once a day and kept; roost.ac until Cloud has said.
// It never waits more than a few seconds, for the pages that show it, and
// after a failure it doesn't ask again for a minute (suffixRetry), since a
// page asks every few seconds while it's open.
func (s *Service) NameSuffix(ctx context.Context) string {
	s.mu.Lock()
	suffix, at, failed := s.suffix, s.suffixAt, s.suffixFailed
	s.mu.Unlock()
	if suffix != "" && time.Since(at) < 24*time.Hour {
		return suffix
	}
	if time.Since(failed) < suffixRetry {
		return cmp.Or(suffix, cloudapi.DefaultNameSuffix)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var info cloudapi.Info
	if err := s.client.do(ctx, false, http.MethodGet, cloudapi.PathInfo, nil, &info); err != nil || info.NameSuffix == "" {
		s.mu.Lock()
		s.suffixFailed = time.Now()
		s.mu.Unlock()
		return cmp.Or(suffix, cloudapi.DefaultNameSuffix)
	}
	s.mu.Lock()
	s.suffix, s.suffixAt = info.NameSuffix, time.Now()
	s.mu.Unlock()
	return info.NameSuffix
}

// suffixRetry is how long NameSuffix waits after failing to ask.
const suffixRetry = time.Minute

// NameAvailable asks Cloud whether a roost.ac name can be had.
func (s *Service) NameAvailable(ctx context.Context, name string) (cloudapi.NameAvailability, error) {
	var a cloudapi.NameAvailability
	err := s.client.do(ctx, false, http.MethodGet, cloudapi.PathNames+url.PathEscape(name), nil, &a)
	return a, err
}

// Start begins linking the lab, asking for name ("" for none): it
// returns the page to open in Cloud, which sends the browser back to
// returnURL ("" for none) when it's done. The lab then asks Cloud until
// the Owner confirms there, the code expires, or Cancel, whether or not
// the browser comes back.
func (s *Service) Start(ctx context.Context, name, returnURL string) (string, error) {
	s.mu.Lock()
	if s.st.Linked {
		s.mu.Unlock()
		return "", errors.New("this lab is already linked to Roostack Cloud")
	}
	s.mu.Unlock()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: s.labName()}}, key)
	if err != nil {
		return "", err
	}
	var started cloudapi.LinkStarted
	err = s.client.do(ctx, false, http.MethodPost, cloudapi.PathLinks,
		cloudapi.LinkRequest{LabName: s.labName(), Name: name, Version: s.version, CSR: csr, ReturnURL: returnURL}, &started)
	if err == nil {
		err = checkOpenURL(started.OpenURL)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.startErr, s.triedName = err.Error(), name
		return "", err
	}
	if s.pending != nil {
		s.pending.cancel()
	}
	pctx, cancel := context.WithDeadline(context.Background(), started.Expires)
	p := &pending{key: key, name: name, started: started, cancel: cancel}
	s.pending, s.startErr, s.triedName = p, "", ""
	go s.poll(pctx, p)
	return started.OpenURL, nil
}

// checkOpenURL accepts only a web page to open: https, or http on this
// machine (a test Cloud).
func checkOpenURL(raw string) error {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" && (u.Scheme == "https" ||
		u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")) {
		return nil
	}
	return fmt.Errorf("Roostack Cloud gave an unexpected page to open (%q)", raw)
}

// poll asks Cloud about p until it's linked, expired or cancelled.
func (s *Service) poll(ctx context.Context, p *pending) {
	t := time.NewTicker(PollEvery)
	defer t.Stop()
	defer p.cancel()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			if s.pending == p {
				s.pending, s.triedName = nil, p.name
				if !s.st.Linked && ctx.Err() == context.DeadlineExceeded {
					s.startErr = "The code expired before it was confirmed in Roostack Cloud. Try again."
				}
			}
			s.mu.Unlock()
			return
		case <-t.C:
		}
		var ls cloudapi.LinkStatus
		err := s.client.do(ctx, false, http.MethodPost, cloudapi.PathLinkStatus, cloudapi.LinkSecret{Secret: p.started.Secret}, &ls)
		s.mu.Lock()
		if s.pending != p {
			s.mu.Unlock()
			return
		}
		p.err = ""
		if err != nil {
			p.err = err.Error()
		}
		s.mu.Unlock()
		if err != nil {
			continue
		}
		switch ls.State {
		case cloudapi.StateLinked:
			if err := s.linked(p, ls); err != nil {
				s.log.Error("Roostack Cloud: linking", "err", err)
				s.mu.Lock()
				s.pending, s.startErr, s.triedName = nil, "Linking didn't finish: "+err.Error(), p.name
				s.mu.Unlock()
			}
			return
		case cloudapi.StateExpired:
			s.mu.Lock()
			if s.pending == p {
				s.pending, s.startErr, s.triedName = nil, "In Roostack Cloud, linking was cancelled or the code expired. Try again.", p.name
			}
			s.mu.Unlock()
			return
		}
	}
}

// linked keeps the certificate Cloud issued for p's key.
func (s *Service) linked(p *pending, ls cloudapi.LinkStatus) error {
	cert, err := certFor(p.key, ls.Certificate)
	if err != nil {
		return err
	}
	keyPEM, err := keyPEM(p.key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != p {
		return errors.New("cancelled")
	}
	if err := s.saveCert(keyPEM, []byte(ls.Certificate)); err != nil {
		return err
	}
	now := s.now()
	s.cert, s.pending, s.triedName = cert, nil, ""
	s.client.renewed()
	s.st = linkState{Linked: true, LabInfo: ls.LabInfo, Name: p.name, Since: now, LastContact: now}
	s.log.Info("Roostack Cloud: lab linked", "account", ls.Account, "lab", ls.LabID)
	if err := s.save(); err != nil {
		return err
	}
	go func() {
		if err := s.RegisterIdentity(context.Background()); err != nil {
			s.log.Warn("Roostack Cloud: registering the recovery identity (tried again at the next check)", "err", err)
		}
	}()
	if p.name != "" {
		go func() {
			if err := s.ClaimName(context.Background(), p.name); err != nil {
				s.log.Error("Roostack Cloud: setting up the lab's roost.ac address", "name", p.name, "err", err)
			}
		}()
	}
	return nil
}

// LabDomain tells the link the lab's address as it starts. A roost.ac
// name that's no longer the lab's address (the Owner chose their own
// domain) stops counting as it: otherwise pages kept showing the old name
// as the address, and unlinking would have dropped the lab's own domain
// (found on VM3, 2026-10-13). The name stays claimed, and can be chosen
// again.
func (s *Service) LabDomain(domain string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Address == "" || strings.EqualFold(s.st.Address, domain) {
		return
	}
	s.log.Info("Roostack Cloud: the lab's address is now its own domain", "was", s.st.Address, "now", domain)
	s.st.Address = ""
	if err := s.save(); err != nil {
		s.log.Error("Roostack Cloud: saving the link", "err", err)
	}
}

// ClaimName claims a roost.ac name for the linked lab and makes it the
// lab's address (UseName), which restarts Roostack. Why it failed is
// also in Status.AddressError.
//
// A lab whose address is a roost.ac name asks Cloud to keep that one
// working (KeepEarlier, SPEC.md §6.6): if the new one then fails (its
// check, or using it), it's given back and the earlier one is the lab's
// again, as it was; if it works, the earlier one keeps working as the
// lab's old address, and is released once that ends (releaseKept). An
// older Cloud releases the earlier name with the claim, as before.
func (s *Service) ClaimName(ctx context.Context, name string) error {
	s.mu.Lock()
	earlier := s.st.Address
	s.mu.Unlock()
	var claim cloudapi.NameClaim
	err := s.client.do(ctx, true, http.MethodPost, cloudapi.PathLabName, cloudapi.NameRequest{Name: name, KeepEarlier: earlier != ""}, &claim)
	claimed := err == nil
	if err == nil && (claim.Name == "" || len(claim.Credentials) == 0) {
		err = errors.New("Roostack Cloud's answer had no name or credentials")
	}
	if err == nil && s.UseName == nil {
		err = errors.New("nothing here can use a roost.ac name")
	}
	if err == nil {
		// Before anything uses it: its credentials do what certificates
		// need (check.go).
		err = s.checkClaim(ctx, claim)
	}
	if err == nil {
		s.mu.Lock()
		s.st.Name, s.st.Address = name, claim.Name
		// Whether the name waits for approval, or was refused, as Cloud
		// says with the claim (nil: it works, or an older Cloud).
		s.st.Names = withName(s.st.Names, claim.Name, claim.Status)
		// One kept at most, as at Cloud: the claim ended any before.
		s.st.Kept, s.st.GiveBack = claim.Kept, ""
		err = s.save()
		s.mu.Unlock()
	}
	if err == nil {
		err = s.UseName(ctx, claim)
	}
	// Claimed but not used, with the earlier name kept: give the new one
	// back, so the earlier one is the lab's at Cloud again. Not when it
	// claimed the name it already uses (a retry, or new credentials): that's
	// its working address, and the one kept, if any, is from a switch before.
	again := claimed && claim.Name == earlier
	var gaveBack error
	if err != nil && claimed && claim.Kept != nil && !again {
		gaveBack = s.giveBack(ctx, claim.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addrErr = ""
	if err != nil {
		s.addrErr = err.Error()
		var e *Error
		if errors.As(err, &e) {
			s.addrErr = e.Message
		}
		if s.st.Address == claim.Name && !again {
			s.st.Address = ""
			if claim.Kept != nil {
				s.st.Address, s.st.Kept = earlier, nil
				if gaveBack != nil {
					s.st.GiveBack = claim.Name
				}
			}
		}
		if serr := s.save(); serr != nil {
			s.log.Error("Roostack Cloud: saving the link", "err", serr)
		}
	}
	return err
}

// giveBack gives Cloud back a name the lab claimed but couldn't use: the
// earlier name it kept is the lab's again (cloudapi.NameRelease).
func (s *Service) giveBack(ctx context.Context, name string) error {
	var out cloudapi.NameReleased
	err := s.client.do(ctx, true, http.MethodPost, cloudapi.PathLabNameRelease, cloudapi.NameRelease{Name: name}, &out)
	if err != nil {
		s.log.Warn("Roostack Cloud: giving back a name the lab couldn't use (tried again at the next check)", "name", name, "err", err)
		return err
	}
	s.log.Info("Roostack Cloud: gave back a name the lab couldn't use", "name", name, "in_use", out.InUse)
	return nil
}

// releaseKept tells Cloud, after a check-in, the names the lab is done
// with: a claimed name it couldn't give back at once (GiveBack), and the
// earlier name Cloud keeps once it's no longer the lab's old address
// (Kept). An older Cloud (404) or one that has let the name go already
// changes nothing; anything else is tried again at the next check.
func (s *Service) releaseKept(ctx context.Context) {
	s.mu.Lock()
	giveBack, kept := s.st.GiveBack, s.st.Kept
	s.mu.Unlock()
	old := ""
	if s.OldAddress != nil {
		old = s.OldAddress()
	}
	done := func(err error) bool {
		var e *Error
		return err == nil || errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusBadRequest)
	}
	if giveBack != "" && done(s.giveBack(ctx, giveBack)) {
		s.mu.Lock()
		if s.st.GiveBack == giveBack {
			s.st.GiveBack = ""
			s.save()
		}
		s.mu.Unlock()
	}
	if kept == nil || strings.EqualFold(old, kept.Name) && s.now().Before(kept.Until) {
		return
	}
	var out cloudapi.NameReleased
	err := s.client.do(ctx, true, http.MethodPost, cloudapi.PathLabNameRelease, cloudapi.NameRelease{Name: kept.Name}, &out)
	if !done(err) {
		s.log.Warn("Roostack Cloud: releasing the lab's earlier name (tried again at the next check)", "name", kept.Name, "err", err)
		return
	}
	if err == nil {
		s.log.Info("Roostack Cloud: released the lab's earlier name, no longer its old address", "name", kept.Name)
	}
	s.mu.Lock()
	if s.st.Kept != nil && s.st.Kept.Name == kept.Name {
		s.st.Kept = nil
		s.save()
	}
	s.mu.Unlock()
}

// certFor checks a certificate (PEM) Cloud issued is for key and current.
func certFor(key *ecdsa.PrivateKey, certPEM string) (*tls.Certificate, error) {
	b, _ := pem.Decode([]byte(certPEM))
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("Roostack Cloud sent no certificate")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("Roostack Cloud's certificate is for another key")
	}
	if time.Now().After(leaf.NotAfter) {
		return nil, errors.New("Roostack Cloud's certificate has already expired")
	}
	return &tls.Certificate{Certificate: [][]byte{b.Bytes}, PrivateKey: key, Leaf: leaf}, nil
}

func keyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// Cancel stops waiting for a link to be confirmed.
func (s *Service) Cancel(ctx context.Context) {
	s.mu.Lock()
	p := s.pending
	s.pending, s.startErr = nil, ""
	if p != nil {
		s.triedName = p.name
	}
	s.mu.Unlock()
	if p == nil {
		return
	}
	p.cancel()
	// Tell Cloud, so the code stops working there too; it expires anyway.
	if err := s.client.do(ctx, false, http.MethodPost, cloudapi.PathLinkCancel, cloudapi.LinkSecret{Secret: p.started.Secret}, nil); err != nil {
		s.log.Warn("Roostack Cloud: cancelling a link", "err", err)
	}
}

// Unlink removes the link: it tells Cloud, then deletes the lab's key.
// If Cloud can't be reached (or refuses), the link is removed here
// anyway, and reached is false.
func (s *Service) Unlink(ctx context.Context) (reached bool, err error) {
	s.mu.Lock()
	linked := s.st.Linked
	s.mu.Unlock()
	if !linked {
		return true, nil
	}
	// Whatever Cloud answers, the link goes here: the account's page can
	// remove the lab there too.
	err = s.client.do(ctx, true, http.MethodDelete, cloudapi.PathLab, nil, nil)
	reached = err == nil || errors.Is(err, ErrUnlinked)
	if !reached {
		s.log.Warn("Roostack Cloud: telling Cloud the lab is unlinked", "err", err)
	}
	s.mu.Lock()
	address, relayed := s.st.Address, s.st.Relay != nil
	s.forget()
	s.st = linkState{}
	s.log.Info("Roostack Cloud: lab unlinked", "cloud_told", reached)
	err = s.save()
	s.mu.Unlock()
	if address != "" && s.Dropped != nil {
		s.Dropped(ctx)
	}
	if relayed && s.Unrelayed != nil {
		s.Unrelayed(ctx)
	}
	return reached, err
}

// DismissForgotten hides the note that Cloud stopped knowing the lab.
func (s *Service) DismissForgotten() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Forgotten, s.st.ForgottenAccount = time.Time{}, ""
	return s.save()
}

// forget deletes the lab's key and certificate (s.mu held).
func (s *Service) forget() {
	for _, f := range []string{"lab.key", "lab.crt"} {
		if err := os.Remove(s.file(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Error("Roostack Cloud: removing the lab's certificate", "file", f, "err", err)
		}
	}
	s.cert = nil
	s.st.Linked = false
	s.st.Storage, s.st.Kept, s.st.GiveBack = nil, nil, ""
	// Not linked, not relayed: the relay's interface goes too.
	if s.st.Relay != nil && s.WireGuard != nil {
		go func() {
			s.relayMu.Lock() // after a refresh dialling changed edges
			defer s.relayMu.Unlock()
			if err := s.WireGuard.RemoveWireGuard(context.Background(), agent.RelayInterface); err != nil {
				s.log.Error("Roostack Cloud: removing the relay's network", "err", err)
			}
		}()
	}
	s.st.Relay = nil
	s.client.renewed()
}

// Check checks in with Cloud: it refreshes what Cloud says about the
// lab, renews the certificate when due, and registers the recovery
// identity if it changed. If Cloud no longer accepts the certificate, the
// lab relinks with its recovery key, and forgets the link only if that's
// refused (SPEC.md §6.6, §6.9).
func (s *Service) Check(ctx context.Context) error {
	s.mu.Lock()
	linked := s.st.Linked
	s.mu.Unlock()
	if !linked {
		return nil
	}
	var info cloudapi.LabInfo
	// answered: Cloud answered the lab's public addresses after info,
	// so its answer is the newer.
	answered := false
	err := s.client.do(ctx, true, http.MethodGet, cloudapi.PathLab, nil, &info)
	if errors.Is(err, ErrUnlinked) {
		if rerr := s.relink(ctx); rerr == nil {
			err = s.client.do(ctx, true, http.MethodGet, cloudapi.PathLab, nil, &info)
		} else {
			s.log.Warn("Roostack Cloud: relinking with the recovery key", "err", rerr)
			if _, refused := refusal(rerr); refused || retryLater(rerr) {
				err = rerr // tried again at the next check; the link is kept
			}
		}
	}
	if err == nil {
		err = s.renewIfDue(ctx)
	}
	if err == nil {
		if rerr := s.RegisterIdentity(ctx); rerr != nil {
			// Not the check's failure: it's tried again at the next one.
			s.log.Warn("Roostack Cloud: registering the recovery identity", "err", rerr)
		}
		reported, rerr := s.report(ctx)
		if rerr != nil {
			s.log.Warn("Roostack Cloud: telling Cloud the lab's report (tried again at the next check)", "err", rerr)
		}
		if perr := s.sendPublic(ctx, true); perr != nil {
			s.log.Warn("Roostack Cloud: telling Cloud what serves the lab's public addresses (tried again at the next check)", "err", perr)
		} else {
			answered = s.Public != nil
		}
		// Names the lab is done with.
		s.releaseKept(ctx)
		// Cloud backup's space, for the pages (kept by StorageUsage).
		if _, serr := s.StorageUsage(ctx); serr != nil {
			s.log.Warn("Roostack Cloud: asking how much Cloud backup space the lab uses (asked again at the next check)", "err", serr)
		}
		// New or removed addresses: how they stand now, for the pages.
		if reported != nil && !sameRecipients(info.Recipients, reported) {
			var fresh cloudapi.LabInfo
			if gerr := s.client.do(ctx, true, http.MethodGet, cloudapi.PathLab, nil, &fresh); gerr == nil {
				info = fresh
			}
		}
	}
	s.mu.Lock()
	now := s.now()
	dropped, unrelayed, publicChanged := false, false, false
	switch {
	case errors.Is(err, ErrUnlinked):
		s.log.Warn("Roostack Cloud no longer accepts this lab's certificate; forgetting the link")
		account := s.st.Account
		dropped, unrelayed = s.st.Address != "", s.st.Relay != nil
		s.forget()
		s.st = linkState{Forgotten: now, ForgottenAccount: account}
	case err != nil:
		s.st.LastTry = now
		if msg, refused := refusal(err); refused {
			// Cloud answered: the lab is in touch, but refused.
			s.st.LastContact, s.st.LastError, s.st.Refused = now, "", msg
		} else {
			s.st.LastError = err.Error()
		}
	default:
		names := info.Names
		if answered {
			names = withPolicy(names, s.st.Names)
		}
		info.Names = s.st.Names
		s.st.LabInfo = info
		publicChanged = s.setNames(names)
		s.st.LastContact, s.st.LastTry, s.st.LastError, s.st.Refused = now, time.Time{}, "", ""
	}
	serr := s.save()
	s.mu.Unlock()
	s.publicChanged(publicChanged)
	if dropped && s.Dropped != nil {
		s.Dropped(ctx)
	}
	if unrelayed && s.Unrelayed != nil {
		s.Unrelayed(ctx)
	}
	if serr != nil {
		return serr
	}
	return err
}

// renewIfDue renews the certificate, with a new key, once two thirds of
// its life has passed.
func (s *Service) renewIfDue(ctx context.Context) error {
	s.mu.Lock()
	cert := s.cert
	s.mu.Unlock()
	if cert == nil || cert.Leaf == nil {
		return nil
	}
	life := cert.Leaf.NotAfter.Sub(cert.Leaf.NotBefore)
	if s.now().Before(cert.Leaf.NotBefore.Add(life * 2 / 3)) {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: cert.Leaf.Subject}, key)
	if err != nil {
		return err
	}
	var rr cloudapi.RenewResponse
	if err := s.client.do(ctx, true, http.MethodPost, cloudapi.PathLabRenew, cloudapi.RenewRequest{CSR: csr}, &rr); err != nil {
		return err
	}
	next, err := certFor(key, rr.Certificate)
	if err != nil {
		return err
	}
	kp, err := keyPEM(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveCert(kp, []byte(rr.Certificate)); err != nil {
		return err
	}
	s.cert = next
	s.client.renewed()
	s.log.Info("Roostack Cloud: the lab's certificate was renewed", "until", next.Leaf.NotAfter)
	return nil
}

// saveCert writes the key (0600) and certificate, each replaced in one
// step (s.mu held).
func (s *Service) saveCert(keyPEM, certPEM []byte) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := fsutil.WritePrivate(s.file("lab.key"), keyPEM); err != nil {
		return err
	}
	return fsutil.WriteFile(s.file("lab.crt"), certPEM, 0o644)
}

// save writes link.json (s.mu held).
func (s *Service) save() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(s.file("link.json"), append(data, '\n'))
}

// Run checks in when Roostack starts, then once a day (hourly while
// Cloud can't be reached), until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for first := true; ; first = false {
		s.mu.Lock()
		st := s.st
		s.mu.Unlock()
		every := checkEvery
		if st.onHold() {
			every = watchEvery
		}
		due := st.Linked && (first || s.now().Sub(st.LastContact) >= every &&
			(st.LastTry.IsZero() || s.now().Sub(st.LastTry) >= retryEvery))
		if due {
			if err := s.Check(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("Roostack Cloud: checking in", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
