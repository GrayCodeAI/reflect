package cmd

import (
	"errors"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

const autonomyFlagUsage = "Autonomy level: manual, semi-auto or yolo"

// autonomyFlag is the value of an --auto flag. A name that is not known is an
// error rather than the strictest level, which would refuse every call.
type autonomyFlag string

func (f *autonomyFlag) String() string { return string(*f) }

func (f *autonomyFlag) Type() string { return "level" }

func (f *autonomyFlag) Set(name string) error {
	name = strings.TrimSpace(name)
	if _, known := safety.LookupAutonomyLevel(name); !known && name != "" {
		return errors.New("use manual, semi-auto or yolo")
	}
	*f = autonomyFlag(name)
	return nil
}

func (f *autonomyFlag) level() safety.AutonomyLevel { return safety.ParseAutonomyLevel(string(*f)) }
