package releasetriagecheck

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	BucketKept      = triageledger.BucketKept
	BucketDropped   = triageledger.BucketDropped
	BucketUnmatched = "unmatched"
)

type (
	Entry   = triageledger.Entry
	Section = changelog.Section
)

func supported(kind string) bool { return triageledger.Supported(kind) }

func buildEntries(kind string, sec Section) ([]Entry, error) {
	return releasetriage.BuildEntries(kind, sec)
}
