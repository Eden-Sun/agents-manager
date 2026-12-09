package config

func (s *Store) SetBeforeCommitForTest(f func()) { s.beforeCommit = f }
