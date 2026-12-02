package codex_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestInputPreflightAccountsForTurnStartMetadata(t *testing.T) {
	driver := codex.New(codex.Config{MaxFrameBytes: 16 << 10})
	spec := domain.LaunchSpec{WorkspaceDir: "/workspace/session", PermissionMode: "on-request"}
	input := domain.TurnInput{Text: "short message"}
	if err := driver.ValidateInput(input, spec, domain.InputModeSend); err != nil {
		t.Fatalf("short input with one root: %v", err)
	}
	for i := range 256 {
		spec.Projects = append(spec.Projects, domain.ProjectRef{
			CanonicalPath: fmt.Sprintf("/workspace/%d/%s", i, strings.Repeat("nested/", 12)),
		})
	}
	if err := driver.ValidateInput(input, spec, domain.InputModeQueue); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("expected project roots to exceed the turn/start budget, got %v", err)
	}
	if err := driver.ValidateInput(input, spec, domain.InputModeSteer); err != nil {
		t.Fatalf("steer does not include sandbox roots: %v", err)
	}
}
