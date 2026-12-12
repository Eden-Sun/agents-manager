package msgtranslate

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
)

type LocalZH struct{}

var _ ZHConverter = LocalZH{}

func (LocalZH) LocalApplies(text string) bool {
	return zhconvert.IsMostlySimplified(text) && !isMostlyEnglish(text)
}

func (LocalZH) ToTraditional(text string) string { return zhconvert.ToTraditional(text) }

func (LocalZH) Model() string { return zhconvert.Model }

func (s *Service) AutoOn(ctx context.Context) bool {
	return s.Auto != nil && s.Auto(ctx)
}

func (s *Service) Worth(content string) bool {
	return len([]rune(content)) <= MaxChars &&
		(isMostlyEnglish(content) || (s.ZH != nil && s.ZH.LocalApplies(content)))
}

func (s *Service) IsQualityRejection(e *apierr.Error) bool { return IsQualityRejection(e) }
