package gateway

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	relayengine "github.com/GrayCodeAI/relay/engine"
)

const (
	// OllamaAddressVar holds the address of Ollama if it isn't OllamaAddress.
	OllamaAddressVar = "OLLAMA_BASE_URL"
	OllamaAddress    = "http://localhost:11434/v1"

	ollama = "ollama"
)

// FindModel returns the provider that has the model a user calls name, and the
// provider's own id for it. The provider can be part of the name, as in
// "openai/gpt-4o". Without one, all providers that are set up are looked at, the
// chosen one first. The name that lists show is good too, in capitals or not,
// unless some provider uses the very name as an id. ok is false if the model
// isn't found.
func (g *Gateway) FindModel(ctx context.Context, provider, name string) (at, id string, ok bool) {
	if name = strings.TrimSpace(name); name == "" {
		return "", "", false
	}
	if at, id, ok = g.findModel(ctx, provider, name, g.modelOf); ok {
		return at, id, true
	}
	// Ollama may have got the model after its list was read.
	if provider = NormalizeProviderID(provider); (provider == "" || provider == ollama) && g.readOllama(ctx) == nil {
		if at, id, ok = g.findModel(ctx, provider, name, g.modelOf); ok {
			return at, id, true
		}
	}
	return g.findModel(ctx, provider, name, g.modelShownAs)
}

func (g *Gateway) findModel(ctx context.Context, provider, name string, in func(ctx context.Context, provider, name string) (id string, ok bool)) (at, id string, ok bool) {
	if provider = NormalizeProviderID(provider); provider != "" {
		if id, ok = in(ctx, provider, name); !ok {
			return "", "", false
		}
		return provider, id, true
	}
	chosen, best := NormalizeProviderID(g.ActiveSelection(ctx).Provider), 0
	for _, candidate := range g.Gateways(ctx) {
		if !candidate.DeploymentConfigured {
			continue
		}
		found, has := in(ctx, candidate.ID, name)
		if !has {
			continue
		}
		rank := 1
		if strings.HasPrefix(name, candidate.ID+"/") {
			rank = 2
		}
		if NormalizeProviderID(candidate.ID) == chosen {
			rank = 3
		}
		if rank > best {
			at, id, best = candidate.ID, found, rank
		}
	}
	return at, id, best > 0
}

// modelOf returns the id that provider has for the model called name.
func (g *Gateway) modelOf(ctx context.Context, provider, name string) (string, bool) {
	models, _ := g.ListModels(ctx, provider, false)
	canonical := g.CanonicalModel(ctx, name)
	for _, wanted := range []string{name, strings.TrimPrefix(name, provider+"/")} {
		for _, m := range models {
			// Ollama adds ":latest" to the names people use.
			if m.ID == wanted || m.CanonicalID == wanted || m.CanonicalID == canonical || m.ID == wanted+":latest" {
				return m.ID, true
			}
		}
	}
	return "", false
}

// modelShownAs returns the id of the model that provider's list shows as name.
func (g *Gateway) modelShownAs(ctx context.Context, provider, name string) (string, bool) {
	models, _ := g.ListModels(ctx, provider, false)
	for _, m := range models {
		if strings.EqualFold(m.DisplayName, name) || strings.EqualFold(m.ID, name) {
			return m.ID, true
		}
	}
	return "", false
}

// UseOllama lets this process use Ollama without setting it up first, because
// it needs no key: at the address in the environment, or the saved one, or else
// the usual one.
func UseOllama() {
	declareReflectIdentity()
	store := relayengine.DefaultStore()
	if _, already := store.(ollamaStore); !already {
		relayengine.SetDefaultStore(ollamaStore{store})
	}
}

// NamesOllama reports whether the user asks for Ollama by name.
func NamesOllama(provider, model string) bool {
	return NormalizeProviderID(provider) == ollama || strings.HasPrefix(strings.TrimSpace(model), ollama+"/")
}

type ollamaStore struct{ secretStore }

func (s ollamaStore) Get(ctx context.Context, account string) (string, error) {
	if account != relayengine.AccountForEnv(OllamaAddressVar) {
		return s.secretStore.Get(ctx, account)
	}
	if address := strings.TrimSpace(os.Getenv(OllamaAddressVar)); address != "" {
		return address, nil
	}
	if address, err := s.secretStore.Get(ctx, account); err == nil && strings.TrimSpace(address) != "" {
		return address, nil
	}
	return OllamaAddress, nil
}

// ollamaList is what came of asking Ollama for its models the last time.
var ollamaList struct {
	sync.Mutex
	address string
	read    time.Time
	err     error
}

// readOllama asks Ollama for its models if it is set up, unless that was done a
// moment ago.
func (g *Gateway) readOllama(ctx context.Context) error {
	if !g.HasCredentialEnv(ctx, OllamaAddressVar) {
		return fmt.Errorf("ollama is not set up")
	}
	address, _ := DefaultStore().Get(ctx, AccountForEnv(OllamaAddressVar))
	ollamaList.Lock()
	defer ollamaList.Unlock()
	if ollamaList.address != address || time.Since(ollamaList.read) > 5*time.Second {
		_, ollamaList.err = g.RefreshCatalog(ctx, ollama)
		ollamaList.address, ollamaList.read = address, time.Now()
	}
	return ollamaList.err
}

// LearnOllamaModels reads what Ollama has if that is the provider, and reports
// whether it answered. Without this it has no model to start with.
func (g *Gateway) LearnOllamaModels(ctx context.Context, provider string) bool {
	return NormalizeProviderID(provider) == ollama && g.readOllama(ctx) == nil
}

// CheckOllama says why Ollama can't answer with the model, or returns nil.
func (g *Gateway) CheckOllama(ctx context.Context, model string) error {
	if _, _, ok := g.FindModel(ctx, ollama, model); ok {
		return nil
	}
	if err := g.readOllama(ctx); err != nil {
		return fmt.Errorf("ollama gave no list of its models: %w. Start it with: ollama serve", err)
	}
	if model = strings.TrimSpace(model); model == "" {
		return fmt.Errorf("no model of Ollama is chosen: name one with --model")
	}
	return fmt.Errorf("ollama has no model called %q. Get it with: ollama pull %s", model, model)
}
