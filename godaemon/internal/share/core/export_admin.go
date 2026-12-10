package core

func FolderBad(message string) error { return folderBad(message) }

func UnsafeRemoteFolderReason(folder, home, rootDir string) (string, bool) {
	return unsafeFolderReason(folder, home, rootDir, "darwin")
}
