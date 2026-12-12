package deps

func standalone() bool {
	d := current.Load()
	return d != nil && d.Standalone
}
