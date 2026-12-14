package agent

import "testing"

func TestSpawnRequestSandboxNormalization(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "", want: ""},
		{in: "AUTO", want: "auto"},
		{in: "os", want: "os"},
		{in: "docker", want: "docker"},
		{in: "NONE", want: "off"},
		{in: "invalid-box", wantErr: true},
	}
	for _, tc := range cases {
		norm, err := (SpawnRequest{
			Prompt:  "do work",
			Sandbox: tc.in,
		}).Normalize()
		if tc.wantErr {
			if err == nil {
				t.Errorf("Sandbox=%q expected error, got nil", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("Sandbox=%q unexpected error: %v", tc.in, err)
			continue
		}
		if norm.Sandbox != tc.want {
			t.Errorf("Sandbox=%q normalized to %q, want %q", tc.in, norm.Sandbox, tc.want)
		}
	}
}
