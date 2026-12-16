package pkg

import "regexp"

var (
	alreadyAliasedPattern = regexp.MustCompile(`^(.+?)x(\..+)?$`)
	ifaceAliasPattern     = regexp.MustCompile(`^(.+?)(\d+)(?:np\d+)?(\..+)?$`)
)

// GetAliasValue returns the PHC alias the daemon publishes for an interface.
// It mirrors linuxptp-daemon pkg/utils.GetAliasValue so the tests accept every
// name pattern the daemon can alias:
//
//	ens2f0 -> ens2fx          ens2f0np0 -> ens2fx
//	ens1f0.100 -> ens1fx.100  enP2s2f0np0 -> enP2s2fx
//
// Names that already carry an alias are returned unchanged.
func GetAliasValue(ifname string) string {
	if ifname == "" {
		return ""
	}
	if alreadyAliasedPattern.MatchString(ifname) {
		return ifname
	}
	matches := ifaceAliasPattern.FindStringSubmatch(ifname)
	if len(matches) < 3 {
		return ifname
	}
	alias := matches[1] + "x"
	if len(matches) > 3 && matches[3] != "" {
		alias += matches[3]
	}
	return alias
}
