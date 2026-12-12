package herdrupgrade

const MaxMinutes = 30

type Window struct {
	OpenedAt string  `json:"opened_at"`
	Until    string  `json:"until"`
	OpenedBy string  `json:"opened_by"`
	Reason   *string `json:"reason"`
}

func optional(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
