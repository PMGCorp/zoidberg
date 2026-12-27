#!/bin/sh
# Pretends to upload the file the write-greeting step wrote, with an API
# token that comes from a secret reference. It prints the token to show that
# the run's output redacts it; a real script wouldn't. When a run is
# reverted, it takes the upload back.
set -eu
# In a dry run write-greeting hasn't run, so there is no path yet: not done.
file="${ZOIDBERG_OUTPUT_WRITE_GREETING_PATH:-}"
# A revert has no outputs of the run it undoes, so the undo works the path out
# from the name, as write-greeting.sh does.
marker="${TMPDIR:-/tmp}/zoidberg-script-demo/$ZOIDBERG_PARAM_NAME.txt.uploaded"
case "$1" in
check)
	[ -n "$file" ] && [ -f "$file.uploaded" ] || exit 1
	;;
apply)
	echo "uploading $file with token $API_TOKEN"
	touch "$file.uploaded"
	;;
check-undone)
	[ ! -e "$marker" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo)
	rm -f "$marker"
	echo "removed the upload of $ZOIDBERG_PARAM_NAME"
	;;
*)
	echo "upload.sh: unknown word: $1" >&2
	exit 2
	;;
esac
