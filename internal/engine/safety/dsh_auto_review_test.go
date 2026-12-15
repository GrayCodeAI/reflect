package safety

import "testing"

func TestParseDSHAutoReviewDecision_ClosedContract(t *testing.T) {
	valid := []string{
		`{"risk":"low","decision":"allow"}`,
		`{"risk":"medium","decision":"allow"}`,
		`{"risk":"medium","decision":"deny"}`,
		`{"risk":"medium","decision":"deny","reason":"outside user instruction"}`,
		`{"risk":"high","decision":"deny","reason":"exfiltrates secret"}`,
	}
	for _, s := range valid {
		if _, err := ParseDSHAutoReviewDecision(s); err != nil {
			t.Errorf("valid shape rejected %s: %v", s, err)
		}
	}

	invalid := []string{
		`{"risk":"high","decision":"allow"}`,
		`{"risk":"low","decision":"deny"}`,
		`{"risk":"low","decision":"allow","reason":"should omit"}`,
		`{"risk":"medium","decision":"allow","extra":1}`,
		`not json`,
	}
	for _, s := range invalid {
		if _, err := ParseDSHAutoReviewDecision(s); err == nil {
			t.Errorf("invalid shape accepted: %s", s)
		}
	}
}
