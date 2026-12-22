package permissions

import (
	"testing"
	"time"
)

func TestRememberedRules_JudgeEveryCommandOfAShellLine(t *testing.T) {
	const allow, deny, ask = "allow", "deny", "ask"
	padding := "echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa; "
	tests := []struct {
		tool, allowed, denied, line, want string
	}{
		{"Bash", "git *", "", "git status", allow},
		{"Bash", "git *", "", "git status && git log --oneline | head -5", allow},
		{"Bash", "npm *", "", "npm test 2>&1 | tail -20; echo \"exit $?\"", allow},
		{"Bash", "npm test > out.txt", "", "npm test > out.txt", allow},
		{"Bash", "*", "", "git status; npm publish > out", allow},
		{"Bash", "git *", "", "git status; npm publish", ask},
		{"Bash", "git *", "", "git status\nnpm publish", ask},
		{"Bash", "git *", "", "git status & npm publish", ask},
		{"Bash", "git *", "", "git status | sh deploy.sh", ask},
		{"Bash", "git *", "", "git log --format=$(npm publish)", ask},
		{"Bash", "git *", "", "git log > main.go", ask},
		{"Bash", "npm *", "", "npm test; cat notes.txt", ask},
		{"PowerShell", "Get-Content *", "", `Get-Content C:\logs\; Remove-Item x`, ask},

		{"Bash", "", "git push *", "git push origin main", deny},
		{"Bash", "*", "git push *", "cd app && git push origin main", deny},
		{"Bash", "*", "git push *", "cd app\ngit push origin main", deny},
		{"Bash", "*", "git push *", "FOO=1 git push origin main", deny},
		{"Bash", "*", "git push *", "/usr/bin/git  push origin main", deny},
		{"Bash", "*", "git push *", "git -C '/my app' -c a.b=c push origin main", deny},
		{"Bash", "*", "git push *", "if true; then git push origin main; fi", deny},
		{"Bash", "*", "git push *", "(git push origin main)", deny},
		{"Bash", "*", "git push *", `cd app && bash -lc "make && git push origin main"`, deny},
		{"Bash", "*", "git push *", padding + "git push origin main", deny},
		{"Bash", "*", "rm *", "find . -name x | xargs -n 1 rm -r", deny},
		{"Bash", "*", "*secret*", "cp src/secret/a b", deny},
		{"PowerShell", "*", "Remove-Item *", `cd C:\app\; remove-item x`, deny},

		{"Bash", "*", "git push *", `git commit -m "docs; git push is manual"`, allow},
		{"Bash", "*", "git push *", "git pull", allow},
		{"Bash", "*", "rm *", "npm run rm-cache", allow},
	}
	for _, tt := range tests {
		rules := NewRememberedRules()
		if tt.allowed != "" {
			rules.Add(RememberedRule{Tool: tt.tool, Pattern: tt.allowed, Allow: true, Source: SourceUserAllow})
		}
		if tt.denied != "" {
			rules.Add(RememberedRule{Tool: tt.tool, Pattern: tt.denied, Source: SourceUserDeny})
		}
		got := ask
		if allowed, found := rules.Check(tt.tool, tt.line, tt.line, time.Now()); found && allowed {
			got = allow
		} else if found {
			got = deny
		}
		if got != tt.want {
			t.Errorf("allow %q, deny %q: %q = %s, want %s", tt.allowed, tt.denied, tt.line, got, tt.want)
		}
	}
}

func TestRememberedRules_ExactDenyHoldsInsideALine(t *testing.T) {
	rules := NewRememberedRules()
	rules.Add(RememberedRule{Tool: "*", Identity: "make deploy", Exact: true, Source: SourceUserDeny})
	for _, line := range []string{"make deploy", "cd app && make deploy"} {
		if allowed, found := rules.Check("Bash", line, line, time.Now()); !found || allowed {
			t.Errorf("%q: allowed=%v found=%v, want denied", line, allowed, found)
		}
	}
	if _, found := rules.Check("Bash", "make deploy-docs", "make deploy-docs", time.Now()); found {
		t.Error("exact rule hit a different command")
	}
}
