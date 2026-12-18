package accounts

// GroupAddArgv is the command that makes user a member of group on goos:
// `dseditgroup -o edit -a <user> -t user <group>` on macOS, `usermod -aG
// <group> <user>` elsewhere. The one definition: AddUserToGroup runs it,
// and denied prints it as the fix when a door is shut.
func GroupAddArgv(goos, user, group string) []string {
	if goos == "darwin" {
		return []string{"dseditgroup", "-o", "edit", "-a", user, "-t", "user", group}
	}
	return []string{"usermod", "-aG", group, user}
}

// AddUserToGroup makes user a member of group (GroupAddArgv); it returns
// the command's exit code.
func AddUserToGroup(r Runner, goos, user, group string) (int, error) {
	argv := GroupAddArgv(goos, user, group)
	_, code, err := r.Run(argv[0], argv[1:]...)
	return code, err
}

// EnsureGroup creates a system group when it does not exist (`groupadd
// --system` on Linux, `dseditgroup -o create` on macOS); a group that is
// there is (0, nil) without running anything.
//
// A failed create is checked once more before it is reported: two
// provisioners at once (two `agent create`, or one racing the package's
// install script) both see "missing" and both create, and the one that
// loses exits non-zero although the group is now there — which is this
// function's success.
func EnsureGroup(r Runner, goos, group string) (int, error) {
	if GroupExists(r, goos, group) {
		return 0, nil
	}
	var code int
	var err error
	if goos == "darwin" {
		_, code, err = r.Run("dseditgroup", "-o", "create", group)
	} else {
		_, code, err = r.Run("groupadd", "--system", group)
	}
	if (code != 0 || err != nil) && GroupExists(r, goos, group) {
		return 0, nil
	}
	return code, err
}
