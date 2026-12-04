package binary

import (
	"fmt"
	"strings"
)

type externNameSet map[string]string

// Instantiation arguments and core exports compare their literal names.
type exactNameSet map[string]struct{}

func exactNames(count uint32) exactNameSet {
	if count < 2 {
		return nil
	}
	return make(exactNameSet)
}

func (names exactNameSet) add(name string) bool {
	if names == nil {
		return true
	}
	if _, exists := names[name]; exists {
		return false
	}
	names[name] = struct{}{}
	return true
}

func (names *externNameSet) add(kind, name string) error {
	if *names == nil {
		*names = make(externNameSet)
	}
	key := canonicalName(name)
	if prev, ok := (*names)[key]; ok {
		return fmt.Errorf("%s name %q conflicts with previous name %q", kind, name, prev)
	}
	(*names)[key] = name
	return nil
}

// Canonicalize names for binding generation. Attributes do not participate.
func canonicalName(name string) string {
	name = strings.ToLower(strings.ReplaceAll(name, "-", ""))
	for _, prefix := range []string{"[method]", "[static]"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			resource, member, _ := strings.Cut(propertyName(rest), ".")
			if resource == member {
				return resource
			}
			return strings.TrimPrefix(rest, "[get]")
		}
	}
	return strings.TrimPrefix(name, "[get]")
}

func validExternName(name string) bool {
	if strings.ContainsRune(name, ':') {
		return validInterfaceName(name)
	}
	if rest, ok := strings.CutPrefix(name, "[constructor]"); ok {
		return isLabel(rest)
	}
	for _, prefix := range []string{"[method]", "[static]"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			resource, member, found := strings.Cut(propertyName(rest), ".")
			return found && isLabel(resource) && isLabel(member)
		}
	}
	return isLabel(propertyName(name))
}

func propertyName(name string) string {
	if rest, ok := strings.CutPrefix(name, "[get]"); ok {
		return rest
	}
	return strings.TrimPrefix(name, "[set]")
}

func validInterfaceName(name string) bool {
	namespace, rest, hasNamespace := strings.Cut(name, ":")
	pkg, projection, hasProjection := strings.Cut(rest, "/")
	item, version, hasVersion := strings.Cut(projection, "@")
	return hasNamespace && hasProjection && isLabel(namespace) && isLabel(pkg) &&
		namespace == strings.ToLower(namespace) && pkg == strings.ToLower(pkg) &&
		isLabel(item) && (!hasVersion || validInterfaceVersion(version))
}

// Accept legacy SemVer and major or zero-major/minor canonical spellings.
func validInterfaceVersion(version string) bool {
	core, build, hasBuild := strings.Cut(version, "+")
	core, prerelease, hasPrerelease := strings.Cut(core, "-")
	if hasBuild && !validVersionIdentifiers(build, false) ||
		hasPrerelease && !validVersionIdentifiers(prerelease, true) {
		return false
	}
	major, rest, hasMinor := strings.Cut(core, ".")
	if !validVersionNumber(major) {
		return false
	}
	if !hasMinor {
		return major != "0" && !hasBuild && !hasPrerelease
	}
	minor, patch, hasPatch := strings.Cut(rest, ".")
	if !validVersionNumber(minor) {
		return false
	}
	if !hasPatch {
		return major == "0" && minor != "0" && !hasBuild && !hasPrerelease
	}
	return validVersionNumber(patch)
}

// A suffix restores the full SemVer while the name keeps its canonical
// compatibility version. Pre-releases keep their full version before build
// metadata regardless of major or minor.
func validInterfaceSuffix(version, suffix string) bool {
	full := version + suffix
	withoutBuild, _, _ := strings.Cut(full, "+")
	core, _, prerelease := strings.Cut(withoutBuild, "-")
	if strings.Count(core, ".") != 2 {
		return false
	}
	if suffix == "" {
		return true // The name was already checked as legacy full SemVer.
	}
	if !validInterfaceVersion(full) {
		return false
	}
	if prerelease {
		return version == withoutBuild
	}
	major, rest, _ := strings.Cut(core, ".")
	minor, _, _ := strings.Cut(rest, ".")
	if major != "0" {
		return version == major
	}
	if minor != "0" {
		return version == major+"."+minor
	}
	return version == core
}

func validVersionNumber(s string) bool {
	if s == "" || len(s) > 1 && s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validVersionIdentifiers(s string, prerelease bool) bool {
	for {
		part, rest, more := strings.Cut(s, ".")
		if part == "" {
			return false
		}
		numeric := true
		for i := range len(part) {
			c := part[i]
			if '0' <= c && c <= '9' {
				continue
			}
			numeric = false
			if !isASCIILetter(c) && c != '-' {
				return false
			}
		}
		if prerelease && numeric && !validVersionNumber(part) {
			return false
		}
		if !more {
			return true
		}
		s = rest
	}
}
