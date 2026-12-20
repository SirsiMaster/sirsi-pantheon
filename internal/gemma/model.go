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

// ConfModel is the Mac's own choice: ~/.sirsi/gemma-model.conf, or with largest
// set ~/.sirsi/gemma-model-max.conf. Empty when absent or blank.
func ConfModel(home string, largest bool) string {
	conf := "gemma-model.conf"
	if largest {
		conf = "gemma-model-max.conf"
	}
	b, err := os.ReadFile(filepath.Join(home, ".sirsi", conf))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Explicit is what the operator set on this Mac, with no Apollo involved:
// flag > GEMMA_MODEL > conf. Empty when none is set.
func Explicit(home, flag string, largest bool) string {
	if m := strings.TrimSpace(flag); m != "" {
		return m
	}
	if m := strings.TrimSpace(os.Getenv("GEMMA_MODEL")); m != "" {
		return m
	}
	return ConfModel(home, largest)
}

// ResolveModel is the one place Pantheon decides which model name to send.
//
//	flag > GEMMA_MODEL > conf, if Apollo lists that exact id
//	     > Apollo's shared Gemma (SharedModel, else the first plain "gemma" id)
//	     > conf (Apollo unreachable or lists no Gemma) > SharedModel
//
// A Mac's own choice (right-sizing through the conf, A32) counts when Apollo can
// serve it; a stale conf naming a model Apollo lacks is ignored. With largest
// set, ~/.sirsi/gemma-model-max.conf is the operator's explicit "largest model"
// choice and wins outright. Asking Apollo is ONE read-only GET of /v1/models:
// it never loads a model or sends a completion, and any failure falls through
// silently.
func ResolveModel(home, flag string, largest bool) string {
	if m := strings.TrimSpace(flag); m != "" {
		return m
	}
	if m := strings.TrimSpace(os.Getenv("GEMMA_MODEL")); m != "" {
		return m
	}
	conf := ConfModel(home, largest)
	if largest && conf != "" {
		return conf
	}
	ids := apolloModels(home)
	for _, id := range ids {
		if conf != "" && id == conf {
			return conf
		}
	}
	first := ""
	for _, id := range ids {
		if id == SharedModel {
			return id
		}
		if first == "" && strings.Contains(strings.ToLower(id), "gemma") {
			first = id
		}
	}
	if first != "" {
		return first
	}
	if conf != "" {
		return conf
	}
	return SharedModel
}

// apolloModels returns Apollo's plain model ids (no "@engine" duplicates), or
// nil on any failure.
func apolloModels(home string) []string {
	apolloMu.RLock()
	base := apolloBase(home)
	apolloMu.RUnlock()
	if base == "" {
		return nil
	}
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(base + "/v1/models")
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return nil
	}
	var ids []string
	for _, m := range list.Data {
		if !strings.Contains(m.ID, "@") {
			ids = append(ids, m.ID)
		}
	}
	return ids
}
