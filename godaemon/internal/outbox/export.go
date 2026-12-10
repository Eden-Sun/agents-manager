package outbox

func WithheldName(name string) bool { return withheldName(asciiLower(name)) }

func ContentIsWithheld(head []byte) bool { return contentIsWithheld(head) }
