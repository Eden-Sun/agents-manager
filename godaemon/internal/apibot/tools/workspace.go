package tools

func CheckRemoteRoot(root string) error {
	_, err := normalizeRoot(root)
	return err
}
