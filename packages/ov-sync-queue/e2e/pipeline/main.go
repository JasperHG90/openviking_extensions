// Command pipeline serves the two things e2e/pipeline.sh fakes around the
// real ov-sync pipeline: OpenViking, and the Nomad OIDC issuer whose workload
// token ov-sync-consumer trades with SeaweedFS's STS for S3 credentials.
//
// The fake OpenViking (FAKE_OV_ADDR) keeps files and folders in memory and
// answers the calls ov-sync-consumer makes: content/write, temp_upload plus
// resources for images, DELETE fs, and fs/ls, which lists OpenViking's
// .abstract.md and .overview.md in every folder. As real OpenViking does
// (localstack spike:ov-sync-consumer-binary-upload/6), a deleted image's
// folder stays listed in its parent for good, as an empty folder whose own
// listing is []. Anything else is logged as
// UNEXPECTED and refused. GET /_files returns every file it holds, uri to
// content, with content that is not UTF-8 shown as sha256:<hex>; GET /_dirs
// every folder (dir, or ghost for a deleted image's); GET /_calls every call
// it took.
//
// The issuer (ISSUER_ADDR, public URL ISSUER) serves OIDC discovery and a
// JWKS, and writes a token to TOKEN_FILE shaped like the workload identity
// Nomad gives job JOB for audience AUD: nomad_job_id JOB and a
// global:default:JOB:... subject.
//
// A second issuer stands in for Vault's identity tokens (VAULT_ISSUER_ADDR,
// public URL VAULT_ISSUER), with its own key. It writes VAULT_TOKEN_FILE,
// shaped like the one `localstack token s3 local-ov-sync` mints for the
// operator: audience VAULT_AUD, subject VAULT_SUB (the operator entity) and
// the claim local_ov_sync = VAULT_LOCAL_OV_SYNC.
package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func main() {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	issuer := os.Getenv("ISSUER")
	token, err := workloadToken(key, issuer, os.Getenv("JOB"), os.Getenv("AUD"), time.Now())
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("TOKEN_FILE"), []byte(token), 0o644); err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(http.ListenAndServe(os.Getenv("ISSUER_ADDR"), issuerHandler(key, issuer))) }()
	if addr := os.Getenv("VAULT_ISSUER_ADDR"); addr != "" {
		vaultKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			log.Fatal(err)
		}
		vaultIssuer := os.Getenv("VAULT_ISSUER")
		now := time.Now()
		vaultToken, err := signToken(vaultKey, map[string]any{
			"iss":           vaultIssuer,
			"aud":           os.Getenv("VAULT_AUD"),
			"sub":           os.Getenv("VAULT_SUB"),
			"local_ov_sync": os.Getenv("VAULT_LOCAL_OV_SYNC"),
			"iat":           now.Unix(),
			"nbf":           now.Unix(),
			"exp":           now.Add(15 * time.Minute).Unix(),
		})
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("VAULT_TOKEN_FILE"), []byte(vaultToken), 0o644); err != nil {
			log.Fatal(err)
		}
		go func() { log.Fatal(http.ListenAndServe(addr, issuerHandler(vaultKey, vaultIssuer))) }()
	}
	ov := &fakeOV{files: map[string][]byte{}, dirs: map[string]bool{}, temp: map[string][]byte{},
		images: map[string]bool{}, ghosts: map[string]bool{}}
	log.Fatal(http.ListenAndServe(os.Getenv("FAKE_OV_ADDR"), ov))
}

const keyID = "nomad-e2e"

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func workloadToken(key *rsa.PrivateKey, issuer, job, aud string, now time.Time) (string, error) {
	if job == "" || aud == "" {
		return "", fmt.Errorf("JOB and AUD must be set")
	}
	return signToken(key, map[string]any{
		"iss":             issuer,
		"aud":             []string{aud},
		"sub":             "global:default:" + job + ":" + job + ":" + job + ":" + aud,
		"nomad_namespace": "default",
		"nomad_job_id":    job,
		"nomad_task":      job,
		"iat":             now.Unix(),
		"nbf":             now.Unix(),
		"exp":             now.Add(time.Hour).Unix(),
	})
}

// signToken signs claims as an RS256 JWT under keyID.
func signToken(key *rsa.PrivateKey, claims map[string]any) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": keyID})
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := b64(header) + "." + b64(body)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

func issuerHandler(key *rsa.PrivateKey, issuer string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                issuer,
			"jwks_uri":                              issuer + "/.well-known/jwks.json",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": keyID, "use": "sig", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	return mux
}

type fakeOV struct {
	mu    sync.Mutex
	files map[string][]byte
	// dirs holds every folder a write created. As in OpenViking, a folder
	// stays when its last file goes, until a recursive delete removes it.
	dirs map[string]bool
	temp map[string][]byte
	// images holds the folders an image upload made; ghosts the ones whose
	// image was deleted, which stay listed but empty.
	images map[string]bool
	ghosts map[string]bool
	calls  []string
}

func parent(uri string) string { return uri[:max(strings.LastIndex(uri, "/"), 0)] }

func (f *fakeOV) mkdirs(uri string) {
	for d := parent(uri); strings.Contains(d, "://"); d = parent(d) {
		f.dirs[d] = true
	}
}

func (f *fakeOV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ok := func(result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": result})
	}
	refuse := func(status int) { http.Error(w, `{"status":"error"}`, status) }
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/_files":
		out := map[string]string{}
		for k, v := range f.files {
			if utf8.Valid(v) {
				out[k] = string(v)
			} else {
				sum := sha256.Sum256(v)
				out[k] = "sha256:" + hex.EncodeToString(sum[:])
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && r.URL.Path == "/_dirs":
		out := map[string]string{}
		for d := range f.dirs {
			out[d] = "dir"
			if f.ghosts[d] {
				out[d] = "ghost"
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && r.URL.Path == "/_calls":
		_ = json.NewEncoder(w).Encode(f.calls)
	case r.Header.Get("Authorization") != "Bearer ov-token":
		refuse(http.StatusUnauthorized)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/content/write":
		var body struct {
			URI     string `json:"uri"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			refuse(http.StatusBadRequest)
			return
		}
		f.calls = append(f.calls, "WRITE "+body.URI)
		f.files[body.URI] = []byte(body.Content)
		f.mkdirs(body.URI)
		ok(nil)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/resources/temp_upload":
		file, _, err := r.FormFile("file")
		if err != nil {
			refuse(http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(file)
		if err != nil {
			refuse(http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("temp-%d", len(f.temp)+1)
		f.temp[id] = raw
		ok(map[string]string{"temp_file_id": id})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/resources":
		var body struct {
			TempID string `json:"temp_file_id"`
			To     string `json:"to"`
			Name   string `json:"source_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || f.temp[body.TempID] == nil || body.To == "" {
			refuse(http.StatusBadRequest)
			return
		}
		folder := strings.TrimSuffix(body.To, "/")
		if _, isFile := f.files[folder]; isFile {
			// OpenViking cannot add a resource where a plain file sits.
			refuse(http.StatusConflict)
			return
		}
		f.calls = append(f.calls, "UPLOAD "+folder+"/"+body.Name)
		// The add replaces whatever the folder held.
		f.removeTree(folder)
		f.files[folder+"/"+body.Name] = f.temp[body.TempID]
		f.dirs[folder] = true
		f.images[folder] = true
		delete(f.ghosts, folder)
		f.mkdirs(folder)
		delete(f.temp, body.TempID)
		ok(nil)
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/fs":
		uri := strings.TrimSuffix(q.Get("uri"), "/")
		f.calls = append(f.calls, "DELETE "+uri)
		if _, isFile := f.files[uri]; isFile {
			delete(f.files, uri)
		} else if f.dirs[uri] && q.Get("recursive") == "true" {
			f.removeTree(uri)
			if f.images[uri] {
				f.ghosts[uri] = true
			} else {
				delete(f.dirs, uri)
			}
		} else if f.dirs[uri] {
			refuse(http.StatusPreconditionFailed)
			return
		} else {
			refuse(http.StatusNotFound)
			return
		}
		ok(nil)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/fs/ls":
		uri := strings.TrimSuffix(q.Get("uri"), "/")
		if !f.dirs[uri] {
			refuse(http.StatusNotFound)
			return
		}
		if f.ghosts[uri] {
			ok([]map[string]any{})
			return
		}
		// OpenViking keeps a summary pair in every folder, so the consumer
		// must look past them to see that a folder is empty.
		entries := []map[string]any{
			{"uri": uri + "/.abstract.md", "isDir": false},
			{"uri": uri + "/.overview.md", "isDir": false},
		}
		for k := range f.files {
			if parent(k) == uri {
				entries = append(entries, map[string]any{"uri": k, "isDir": false})
			}
		}
		for d := range f.dirs {
			if parent(d) == uri {
				entries = append(entries, map[string]any{"uri": d, "isDir": true})
			}
		}
		ok(entries)
	default:
		f.calls = append(f.calls, "UNEXPECTED "+r.Method+" "+r.URL.Path)
		refuse(http.StatusNotImplemented)
	}
}

// removeTree drops every file and folder under uri, keeping uri itself.
func (f *fakeOV) removeTree(uri string) {
	for k := range f.files {
		if strings.HasPrefix(k, uri+"/") {
			delete(f.files, k)
		}
	}
	for d := range f.dirs {
		if strings.HasPrefix(d, uri+"/") {
			delete(f.dirs, d)
			delete(f.images, d)
			delete(f.ghosts, d)
		}
	}
}
