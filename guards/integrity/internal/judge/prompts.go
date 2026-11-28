package judge

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/archie-platform/archipelago/guards/integrity/internal/audit"
	"github.com/archie-platform/archipelago/sdk/systemone"
)

// Every instruction sent to the model is a file under prompts/.
//
//go:embed prompts/*.json
var promptFiles embed.FS

type choicePrompt struct {
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

type findingPrompt struct {
	Instructions string `json:"instructions"`
	WhenFalse    string `json:"whenFalse"`
}

func loadPrompt[T any](name string) T {
	data, err := promptFiles.ReadFile("prompts/" + name + ".json")
	if err != nil {
		panic(fmt.Sprintf("judge: missing prompt %s: %v", name, err))
	}
	var p T
	if err := json.Unmarshal(data, &p); err != nil {
		panic(fmt.Sprintf("judge: prompt %s: %v", name, err))
	}
	return p
}

func choiceQuestion(name string) systemone.Question {
	p := loadPrompt[choicePrompt](name)
	return systemone.Choice(p.Instructions, p.Criteria)
}

func findingQuestion(f audit.Finding) systemone.Question {
	kind := "signal"
	if f.Kind == audit.KindViolation {
		kind = "proven finding"
	}
	p := loadPrompt[findingPrompt]("finding")
	text := strings.NewReplacer("{{kind}}", kind, "{{rule}}", f.RuleID, "{{title}}", f.Title).Replace(p.Instructions)
	return systemone.Bool(text, f.Mechanism, p.WhenFalse)
}
