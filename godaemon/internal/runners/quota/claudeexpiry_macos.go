package quota

const remoteBatchDarwinGuard = `if [ "$(uname -s 2>/dev/null)" = "Darwin" ]; then
while [ $# -ge 3 ]; do
printf '%s\t\tNONE\n' "$1"
shift 3
done
exit 0
fi
`

func credentialsFileIsLiveSource(goos string) bool {
	return goos != "darwin"
}
