package appliance

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// UpgradeTestTimeout is how long the level 2 upgrade test (TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts) may take for one
// Ubuntu release; it runs the releases one after the other, so `go test -timeout` of a run of all of them needs that many times it.
// UpgradeTestLeaseTime is the lease time of its lab's DHCP pool. The devices never renew their leases (udhcpc exits after the
// first), and the test checks them until its end: a lease must outlast the test, also an emulated one, or Kea reclaims it before
// the last check and an upgrade that kept it looks like one that lost it.
const (
	UpgradeTestTimeout   = 100 * time.Minute
	UpgradeTestLeaseTime = 24 * time.Hour
)

// PreviousStoreVersion decides what the update from the previous release does to the store (#179, plan D41), from the store
// schema version of each of the files the previous release wrote (the pointer, the revision and the status files, as the level 2
// upgrade test reads them on the host) and the version of the build under test: it returns the previous release's version and
// whether the update migrates the store (with a .bak-v<old> backup of each file, and the downgrade refused until schema-restore).
// Between releases of one store version nothing is migrated and the previous release reads the files as they are, so the test
// does not assume a version: the nightly job names the release before the one being made, whichever versions they have. Files of
// different versions, or of a version newer than the build's, are an error.
func PreviousStoreVersion(files map[string]int, current int) (version int, migrates bool, err error) {
	if len(files) == 0 {
		return 0, false, fmt.Errorf("the previous release left no store files")
	}
	names := make([]string, 0, len(files))
	for f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		v := files[f]
		if v < 1 {
			return 0, false, fmt.Errorf("%s has no store schema version (%d)", f, v)
		}
		if version == 0 {
			version = v
		}
		if v != version {
			return 0, false, fmt.Errorf("the store files have different schema versions (%s: %d, %s: %d)", names[0], version, f, v)
		}
	}
	if version > current {
		return 0, false, fmt.Errorf("the previous release writes the store at schema version %d, newer than this build's %d: the update would be a downgrade", version, current)
	}
	return version, version < current, nil
}

// ReleaseImage is the image of the published releases, ReleaseRepository the repository whose GitHub releases carry install.sh.
const (
	ReleaseImage      = "ghcr.io/andste82/chaos-gateway"
	ReleaseRepository = "https://github.com/Andste82/chaos-gateway"
)

// ReleaseInstallCommand is the documented installation of a published release (docs/install.md): install.sh from the GitHub
// release, which fetches the host setup of that release for Docker and pulls the image from ghcr.io, with lan0 as the test
// interface. version "" is the command of the README and the installation guide: install.sh of the newest release, without
// --version, so that the gateway runs the tag latest (CHAOSGW_VERSION=latest).
func ReleaseInstallCommand(version string) string {
	if version == "" {
		return "curl -fsSL " + ReleaseRepository + "/releases/latest/download/install.sh | sudo sh -s -- --test-interface lan0"
	}
	return "curl -fsSL " + ReleaseRepository + "/releases/download/v" + version + "/install.sh | sudo sh -s -- --version " + version + " --test-interface lan0"
}

// UpgradeLatestOn is the Ubuntu release on which the level 2 upgrade test installs the previous release as most users have it,
// with the tag latest; on the others it installs it pinned (--version). The two take different branches of the previous
// release's update.sh: with latest, the update keeps the tag and moves it to the new image under the running containers, and the
// way back puts it on the old image by its id (docs/recovery.md); pinned, every step names another tag.
const UpgradeLatestOn = "26.04"

// UpgradeInstall is how the level 2 upgrade test installs the previous release on one Ubuntu release, and so which tag the
// gateway runs until the way back.
type UpgradeInstall struct {
	// Latest: installed with ReleaseInstallCommand(""), the tag is latest; else pinned to the previous version.
	Latest bool
	// Command installs the previous release.
	Command string
	// Tag is CHAOSGW_VERSION of .env after the installation: the previous version, or latest. With latest it stays latest across
	// the update and the way back; pinned it becomes UnderTest after the update and the previous version after the way back.
	Tag string
	// Note says why the test installs pinned on UpgradeLatestOn, empty otherwise.
	Note string
}

// UnderTest is the tag of the image under test on a pinned gateway; on one of the tag latest, the image under test is loaded as
// latest (as a pull of the new release moves that tag).
const UnderTest = "under-test"

// Image is the reference of the image the gateway runs after the installation (and, with latest, after the update too).
func (u UpgradeInstall) Image() string { return ReleaseImage + ":" + u.Tag }

// UpdateTag is the tag under which the image under test is loaded and that the update goes to.
func (u UpgradeInstall) UpdateTag() string {
	if u.Latest {
		return "latest"
	}
	return UnderTest
}

// UpdateArgs are the arguments of update.sh for the update to the image under test (loaded already): a pinned gateway names the
// version, one of the tag latest runs update.sh as the installation guide says, without --version.
func (u UpgradeInstall) UpdateArgs() string {
	if u.Latest {
		return "--no-pull"
	}
	return "--no-pull --version " + UnderTest
}

// UpgradeInstallFor decides the installation of the previous release on the Ubuntu release ubuntu. newest is the tag of the
// release GitHub marks as the latest (vX.Y.Z), which install.sh without --version installs and ghcr.io's latest names. The latest
// install is the previous release only when previous is that release: otherwise (the update from an older release, a release
// candidate, which is never latest) the test installs pinned, and Note says why.
func UpgradeInstallFor(ubuntu, previous, newest string) UpgradeInstall {
	pinned := UpgradeInstall{Command: ReleaseInstallCommand(previous), Tag: previous}
	if ubuntu != UpgradeLatestOn {
		return pinned
	}
	if newest != "v"+previous {
		got := strings.TrimSpace(newest)
		if got == "" {
			got = "unknown"
		}
		pinned.Note = fmt.Sprintf("the newest release is %s, not v%s: install.sh without --version would install that one, so the previous release is installed pinned on %s too, and the update of a gateway that runs latest is not tested", got, previous, ubuntu)
		return pinned
	}
	return UpgradeInstall{Latest: true, Command: ReleaseInstallCommand(""), Tag: "latest"}
}
