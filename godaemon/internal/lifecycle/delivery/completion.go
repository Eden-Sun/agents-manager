package delivery

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
)

func MayPressRetrySubmit(kind, screen, text string, positiveEvidence, pressedAgain bool) bool {
	return !pressedAgain &&
		!positiveEvidence &&
		composer.BoxStateWithin(kind, screen, composer.TypedTail(text)) == composer.BoxNonEmpty &&
		!panetext.InvisibleReviewNotice(screen) &&
		ComposerStillHolds(kind, screen, text)
}
