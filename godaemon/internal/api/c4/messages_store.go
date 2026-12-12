package c4

import (
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var messagesStore atomic.Pointer[db.CoreStore]

func ConfigureMessagesStore(s *db.CoreStore) {
	messagesStore.Store(s)
}

func ResetMessagesStore() {
	messagesStore.Store(nil)
}
