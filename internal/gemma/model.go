package gemma

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The two models that are byte-identical on every Mac. SharedModel is the
// default Gemma everywhere Pantheon names one; SharedQwen is listed so the
// cleaner can protect it.
const (
	SharedModel = "sirsi/gemma-4-12B-it-abliterated-8bit"
	SharedQwen  = "sirsi/Qwen4-35B-A3B-abliterated-4bit-g64"

	apolloDefaultPort = 8520
)

// apolloBase names Apollo's router for home: the port file, else 8520. An empty
// result means "do not ask Apollo". Guarded per Rule A21; tests of OTHER
// packages swap it so they never reach a real Apollo.
var (
	apolloMu   sync.RWMutex
	apolloBase = func(home string) string {
		port := apolloDefaultPort
		if b, err := os.ReadFile(filepath.Join(home, ".sirsi", "gemma-server.port")); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p > 0 && p < 65536 {
				port = p
			}
		}
		return "http://127.0.0.1:" + strconv.Itoa(port)
	}
)

// SetApolloBase replaces the Apollo address lookup and returns a restore func.
// Tests only; an empty string from fn disables the Apollo step.
func SetApolloBase(fn func(home string) string) (restore func()) {
	apolloMu.Lock()
	old := apolloBase
	apolloBase = fn
	apolloMu.Unlock()
	return func() { apolloMu.Lock(); apolloBase = old; apolloMu.Unlock() }
}

// ResolveModel is the one place Pantheon decides which model name to send.
//
//	flag > GEMMA_MODEL > Apollo's /v1/models > ~/.sirsi/gemma-model.conf > SharedModel
//
// With largest set, ~/.sirsi/gemma-model-max.conf is the operator's explicit "largest
// model" choice and wins over Apollo. Asking Apollo is a read-only GET of
// /v1/models: it never loads a model or sends a completion, and any failure
// falls through silently.
func ResolveModel(home, flag string, largest bool) string {
	if m := strings.TrimSpace(flag); m != "" {
		return m
	}
	if m := strings.TrimSpace(os.Getenv("GEMMA_MODEL")); m != "" {
		return m
	}
	conf := "gemma-model.conf"
	if largest {
		conf = "gemma-model-max.conf"
	}
	var fromConf string
	if b, err := os.ReadFile(filepath.Join(home, ".sirsi", conf)); err == nil {
		fromConf = strings.TrimSpace(string(b))
	}
	if largest && fromConf != "" {
		return fromConf
	}
	if m := apolloGemma(home); m != "" {
		return m
	}
	if fromConf != "" {
		return fromConf
	}
	return SharedModel
}

// apolloGemma returns SharedModel when Apollo lists it, else the first plain id
// (no "@engine" suffix) containing "gemma", else "".
func apolloGemma(home string) string {
	apolloMu.RLock()
	base := apolloBase(home)
	apolloMu.RUnlock()
	if base == "" {
		return ""
	}
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(base + "/v1/models")
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return ""
	}
	first := ""
	for _, m := range list.Data {
		if strings.Contains(m.ID, "@") {
			continue
		}
		if m.ID == SharedModel {
			return m.ID
		}
		if first == "" && strings.Contains(strings.ToLower(m.ID), "gemma") {
			first = m.ID
		}
	}
	return first
}
