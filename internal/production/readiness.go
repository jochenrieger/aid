package production

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

const runtimeURL = "http://127.0.0.1:3140/api/v1/setup/runtime"
const runtimeLimit = 8 << 10

func runtimeEndpoint(port int) string {
	if !validPort(port) {
		port = Port
	}
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/api/v1/setup/runtime"
}

// RuntimeProof contains only the exact authenticated running-selection schema.
type RuntimeProof struct {
	Launch                string  `json:"-"`
	Schema                string  `json:"schema"`
	Mode                  string  `json:"mode"`
	ProducerID            *string `json:"producerId"`
	RegistrationDigest    *string `json:"registrationDigest"`
	CatalogueContext      *string `json:"catalogueContext"`
	RegistrationConfirmed bool    `json:"registrationConfirmed"`
	WorkerOwned           bool    `json:"workerOwned"`
}

func decodeRuntime(data []byte) (*RuntimeProof, error) {
	var out RuntimeProof
	fields, err := names.StrictObject(data)
	if len(data) > runtimeLimit || err != nil || !names.HasMembers(fields, "schema", "mode", "producerId", "registrationDigest", "catalogueContext", "registrationConfirmed", "workerOwned") || strictJSON(data, &out) != nil {
		return nil, refusal("runtime proof is invalid")
	}
	// encoding/json accepts null for strings and booleans; these members must
	// have their exact scalar types, including negative proof responses.
	for _, field := range []string{"schema", "mode"} {
		var s string
		if len(fields[field]) == 0 || fields[field][0] != '"' || json.Unmarshal(fields[field], &s) != nil {
			return nil, refusal("runtime proof is invalid")
		}
	}
	for _, field := range []string{"registrationConfirmed", "workerOwned"} {
		if string(fields[field]) != "true" && string(fields[field]) != "false" {
			return nil, refusal("runtime proof is invalid")
		}
	}
	validDigest := func(p *string) bool { return p == nil || work.ValidContext(*p) }
	if out.Schema != "aid.setup-runtime/1" || !validDigest(out.RegistrationDigest) || !validDigest(out.CatalogueContext) || out.ProducerID != nil && !setupstore.ValidID(setupstore.PrefixProducer, *out.ProducerID) || (out.ProducerID == nil) != (out.RegistrationDigest == nil) {
		return nil, refusal("runtime proof is invalid")
	}
	switch out.Mode {
	case "none":
		if out.ProducerID != nil || out.WorkerOwned || out.CatalogueContext != nil && *out.CatalogueContext != work.NoneContext() {
			return nil, refusal("runtime none proof is invalid")
		}
	case "external":
		if out.WorkerOwned {
			return nil, refusal("runtime external proof is invalid")
		}
	case "bundled":
		if out.ProducerID == nil {
			return nil, refusal("runtime bundled proof is invalid")
		}
	default:
		return nil, refusal("runtime mode is invalid")
	}
	return &out, nil
}

// readRuntime has one fixed address, no proxy, redirects, query or request body.
// Its credential is never returned in diagnostics or passed to a subprocess.
func readRuntime(ctx context.Context, token string) (*RuntimeProof, error) {
	return readRuntimeAt(ctx, Port, token)
}

func readRuntimeAt(ctx context.Context, port int, token string) (*RuntimeProof, error) {
	client := runtimeHTTPClient()
	defer client.CloseIdleConnections()
	return fetchRuntimeAt(ctx, port, token, client)
}

func runtimeHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true}, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
}

func fetchRuntime(ctx context.Context, token string, client *http.Client) (*RuntimeProof, error) {
	return fetchRuntimeAt(ctx, Port, token, client)
}

func computeRuntimeHMAC(token, domain, authority, nonce, detail string) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(domain))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(authority))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(nonce))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(detail))
	return mac.Sum(nil)
}

func fetchRuntimeAt(ctx context.Context, port int, token string, client *http.Client) (*RuntimeProof, error) {
	if !validPort(port) {
		port = Port
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var nonceBytes [32]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return nil, refusal("runtime readiness randomness unavailable")
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes[:])
	timestamp := time.Now().UTC().Format(time.RFC3339)
	authority := "127.0.0.1:" + strconv.Itoa(port)
	proof := base64.RawURLEncoding.EncodeToString(
		computeRuntimeHMAC(token, "aid-setup-runtime-v1", authority, nonce, timestamp),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, runtimeEndpoint(port), nil)
	if err != nil {
		return nil, refusal("runtime readiness request unavailable")
	}
	req.Header.Set("X-AID-Auth", "v1."+nonce+"."+timestamp+"."+proof)
	response, err := client.Do(req)
	if err != nil {
		return nil, refusal("authenticated runtime readiness is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, refusal("authenticated runtime readiness was refused")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, runtimeLimit+1))
	if err != nil || len(data) > runtimeLimit {
		return nil, refusal("runtime proof exceeds the response bound or is unreadable")
	}
	bodySum := sha256.Sum256(bytes.TrimSpace(data))
	gotProof, err := base64.RawURLEncoding.Strict().DecodeString(response.Header.Get("X-AID-Auth-Proof"))
	launch := response.Header.Get("X-AID-Launch")
	if launch != "" {
		nonce += "\n" + launch
	}
	wantProof := computeRuntimeHMAC(token, "aid-setup-runtime-ok-v1", authority, nonce, hex.EncodeToString(bodySum[:]))
	if err != nil || !hmac.Equal(gotProof, wantProof) {
		return nil, refusal("runtime readiness listener failed AID identity verification")
	}
	out, err := decodeRuntime(data)
	if err == nil {
		out.Launch = launch
	}
	return out, err
}

func systemBoundView(ctx context.Context, directory, expected string) (control.Envelope, string) {
	client, ok := control.NewClient(directory).(control.BoundProvider)
	if !ok {
		return control.Envelope{}, ""
	}
	return client.ViewBound(ctx, expected)
}

func (o *Operator) selectedReady(ctx context.Context, j Job, s Spec, epochBefore string) (bool, error) {
	cfg := work.Config{Directory: s.Catalogue, DirectoryReader: o.Host.ProviderDependencies.Reader}
	var selected *catalogueprovider.Selection
	dynamicControl := j == Control && s.Mode == setupstore.ModeNone
	if dynamicControl {
		var err error
		selected, err = catalogueprovider.ConfirmedWorkspace(ctx, s.State, o.Host.ProviderDependencies, nil)
		if err != nil {
			return false, nil
		}
		if selected != nil {
			defer selected.Close()
			reg := selected.Registration()
			cfg.Directory, cfg.CatalogueEvidence = reg.CatalogueDirectory, &reg.CatalogueEvidence
		}
	}
	reader := work.New(cfg)
	defer reader.Close()
	expected, proved := reader.SourceContext()
	if !proved {
		return false, nil
	}
	if j == Control {
		if o.Host.BoundView == nil {
			return false, nil
		}
		_, epoch, err := o.readEpoch()
		if err != nil || epoch == epochBefore {
			return false, nil
		}
		envelope, proof := o.Host.BoundView(ctx, s.State, expected)
		_, after, err := o.readEpoch()
		if err != nil || after != epoch || proof != expected || envelope.Epoch != "" && envelope.Epoch != epoch {
			return false, nil
		}
		if dynamicControl {
			current, err := catalogueprovider.ConfirmedWorkspace(ctx, s.State, o.Host.ProviderDependencies, selected)
			if current != selected {
				current.Close()
				return false, nil
			}
			if err != nil {
				return false, nil
			}
		}
		// A verified bound client proves its answering epoch independently of
		// the unavailable empty display envelope when projection is missing.
		still, valid := reader.SourceContext()
		if !valid || still != expected {
			return false, nil
		}
		return envelope.Availability == control.AvailabilityOK && envelope.Epoch == epoch || envelope.Availability == control.AvailabilityUnavailable && envelope.Epoch == "" && len(envelope.Enrollments) == 0, nil
	}
	port := s.effectivePort()
	h := o.health(ctx, port)
	if h == nil || h.Revision != s.Revision() || h.Modified == nil || *h.Modified || (o.Host.Runtime == nil && o.Host.RuntimeAt == nil) {
		return false, nil
	}
	var producer, digest *string
	var revalidate func() bool
	if s.Producer != "" {
		selection, err := o.openSelected(ctx, s)
		if err != nil {
			return false, nil
		}
		defer selection.Close()
		id, hash := selection.Registration().ProducerID, selection.Digest()
		producer, digest = &id, &hash
		revalidate = func() bool { return selection.Revalidate(ctx) == nil }
	}
	token, err := state.ReadOperatorToken(s.State)
	if err != nil {
		return false, refusal("existing readiness credential is unavailable; inspect token file permissions without replacing it")
	}
	runtime, err := o.runtimeProof(ctx, port, token)
	if err != nil || runtime == nil {
		return false, nil
	}
	if runtime.Schema != "aid.setup-runtime/1" {
		return false, nil
	}
	if s.Version == 4 {
		rev, pid, ok := strings.Cut(runtime.Launch, ".")
		n, err := strconv.Atoi(pid)
		if !ok || rev != s.Revision() || err != nil || n <= 0 || epochBefore != "" && pid != epochBefore {
			return false, nil
		}
	}
	// When the LaunchAgent starts in default zero-config mode ("none"), the
	// dashboard may dynamically activate or resume a confirmed bundled workspace
	// in-process. Verify that dynamic bundled selection cryptographically against
	// its private capsule, applied setup registration, AND current primary root.
	if s.Mode == "none" && runtime.Mode == "bundled" && runtime.ProducerID != nil && runtime.RegistrationConfirmed && runtime.WorkerOwned {
		dynSelection, err := catalogueprovider.ConfirmedWorkspace(ctx, s.State, o.Host.ProviderDependencies, nil)
		if err != nil || dynSelection == nil {
			return false, nil
		}
		defer dynSelection.Close()
		dynReg := dynSelection.Registration()
		dynID, dynHash := dynReg.ProducerID, dynSelection.Digest()
		dynReader := work.New(work.Config{Directory: dynReg.CatalogueDirectory, DirectoryReader: o.Host.ProviderDependencies.Reader})
		defer dynReader.Close()
		dynExpected, dynProved := dynReader.SourceContext()
		if !dynProved || !equalProof(runtime.ProducerID, &dynID) || !equalProof(runtime.RegistrationDigest, &dynHash) ||
			runtime.CatalogueContext == nil || *runtime.CatalogueContext != dynExpected || dynSelection.Revalidate(ctx) != nil {
			return false, nil
		}
		dynAfter, dynValid := dynReader.SourceContext()
		return dynValid && dynAfter == dynExpected, nil
	}
	// Selector-free external definitions have no registration to confirm.
	legacyExternal := s.Version == 4 && s.Mode == "external" && s.Producer == ""
	if runtime.Mode != s.Mode || !equalProof(runtime.ProducerID, producer) || !equalProof(runtime.RegistrationDigest, digest) || runtime.CatalogueContext == nil || *runtime.CatalogueContext != expected || (!legacyExternal && !runtime.RegistrationConfirmed) || runtime.WorkerOwned != (s.Mode == "bundled") {
		return false, nil
	}
	if revalidate != nil && !revalidate() {
		return false, nil
	}
	after, valid := reader.SourceContext()
	return valid && after == expected, nil
}

func equalProof(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
