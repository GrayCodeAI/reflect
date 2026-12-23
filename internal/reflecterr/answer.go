package reflecterr

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// answer is what became of a request that a provider didn't fulfill.
type answer struct {
	provider string
	words    string
	status   int    // of HTTP, 0 if there was no answer
	request  string // the id that the provider's support asks for
}

var (
	routerPart = regexp.MustCompile(`^deployment router: (?:all deployments failed for "[^"]*": )?`)
	relayPart  = regexp.MustCompile(`^relay: (\S+?)(?: [a-z_ ]+ failed(?: \(HTTP (\d{3})\))?(?: \[request_id=([^\]]*)\])?(?:: |$)|: )`)
	// Up to version 1.2 Relay kept only the status after the last try.
	triesPart = regexp.MustCompile(`^max retries \(\d+\) exceeded: (?:HTTP (\d{3})$)?`)

	told = regexp.MustCompile(`(?s)^(\S+): (.*) \(HTTP (\d{3})(?:, request ([^)]*))?\)$`)
)

// parseAnswer reads the text of an error from Relay, or of an answer. The number
// in "(HTTP 401)" is the status; the request id and the words of the provider
// can have any other number in them.
func parseAnswer(text string) answer {
	if m := told.FindStringSubmatch(text); m != nil && m[1] != "relay" {
		status, _ := strconv.Atoi(m[3])
		return answer{provider: m[1], words: m[2], status: status, request: m[4]}
	}
	a := answer{words: routerPart.ReplaceAllString(text, "")}
	for {
		m := relayPart.FindStringSubmatch(a.words)
		if m == nil {
			break
		}
		// The outer part names the provider, an inner one its address.
		a.provider, a.request, a.words = cmp.Or(a.provider, m[1]), cmp.Or(m[3], a.request), a.words[len(m[0]):]
		if status, err := strconv.Atoi(m[2]); err == nil {
			a.status = status
		}
	}
	if m := triesPart.FindStringSubmatch(a.words); m != nil {
		a.words = a.words[len(m[0]):]
		if status, err := strconv.Atoi(m[1]); err == nil {
			a.status = status
		}
	}
	return a
}

func (a answer) String() string {
	text := a.words
	if a.provider != "" {
		text = a.provider + ": " + cmp.Or(text, "no reason given")
	}
	switch {
	case a.status == 0:
		return text
	case a.request == "":
		return fmt.Sprintf("%s (HTTP %d)", text, a.status)
	default:
		return fmt.Sprintf("%s (HTTP %d, request %s)", text, a.status, a.request)
	}
}

// Reason is the text of a failed model request for people: who refused it, in
// whose words, and what the provider's support asks for. Relay writes the way
// that the request took in front of that.
func Reason(text string) string {
	return parseAnswer(strings.TrimSpace(text)).String()
}
