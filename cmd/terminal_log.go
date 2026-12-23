package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
)

// terminalLog writes the warnings of Reflect for people, one line each. The
// commands that show an interface or keep a log file set a handler of their own.
type terminalLog struct {
	out   io.Writer
	attrs string
}

func (terminalLog) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelWarn }

func (l terminalLog) Handle(_ context.Context, r slog.Record) error {
	// Relay warns about every attempt that it repeats. If the last one fails
	// too, its error says so.
	frame, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
	if r.Level < slog.LevelError && strings.HasPrefix(frame.Function, "github.com/GrayCodeAI/relay/provider/") {
		return nil
	}
	var line strings.Builder
	kind := "warning: "
	if r.Level >= slog.LevelError {
		kind = "error: "
	}
	line.WriteString(kind + r.Message + l.attrs)
	r.Attrs(func(a slog.Attr) bool {
		line.WriteString(attrText(a))
		return true
	})
	_, err := fmt.Fprintln(l.out, line.String())
	return err
}

func (l terminalLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		l.attrs += attrText(a)
	}
	return l
}

func (l terminalLog) WithGroup(string) slog.Handler { return l }

func attrText(a slog.Attr) string {
	value := a.Value.String()
	if strings.ContainsAny(value, " \n\t\"=") {
		value = strconv.Quote(value)
	}
	return " " + a.Key + "=" + value
}
