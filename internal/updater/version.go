package updater

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// StableVersion holds a strict vMAJOR.MINOR.PATCH semantic version.
type StableVersion struct {
	Major int
	Minor int
	Patch int
}

// InferChannel maps a build version string to its update channel:
// "edge" -> edge, strict "vMAJOR.MINOR.PATCH" -> stable, anything else -> dev.
func InferChannel(version string) domain.UpdateChannel {
	v := strings.TrimSpace(version)
	if v == "edge" {
		return domain.UpdateChannelEdge
	}
	if _, ok := ParseStableVersion(v); ok {
		return domain.UpdateChannelStable
	}
	return domain.UpdateChannelDev
}

// ParseStableVersion parses a strict "vMAJOR.MINOR.PATCH" tag with no prerelease
// or build metadata suffix and no leading zeros on multi-digit components.
func ParseStableVersion(raw string) (StableVersion, bool) {
	v := strings.TrimSpace(raw)
	if !strings.HasPrefix(v, "v") || strings.ContainsAny(v, "-+") {
		return StableVersion{}, false
	}
	parts := strings.Split(v[1:], ".")
	if len(parts) != 3 {
		return StableVersion{}, false
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return StableVersion{}, false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return StableVersion{}, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return StableVersion{}, false
		}
		nums[i] = n
	}
	return StableVersion{Major: nums[0], Minor: nums[1], Patch: nums[2]}, true
}

// CompareStableVersions returns -1 if a < b, 0 if a == b, and +1 if a > b.
func CompareStableVersions(a, b StableVersion) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	return 0
}

// IsValidCommitSHA reports whether s is a 40-character lowercase hexadecimal Git SHA.
func IsValidCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// PlatformAssetName maps a GOOS/GOARCH pair to its release binary asset filename.
func PlatformAssetName(goos, goarch string) (string, bool) {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "zavod-linux-amd64", true
	case "darwin/arm64":
		return "zavod-darwin-arm64", true
	default:
		return "", false
	}
}

// ParseSHA256Sums extracts the unique lowercase 64-hex SHA-256 digest for assetName
// from a SHA256SUMS file. Missing, malformed, or duplicate entries are rejected.
func ParseSHA256Sums(data []byte, assetName string) (string, error) {
	if strings.TrimSpace(assetName) == "" {
		return "", fmt.Errorf("asset name is required")
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	var matched string
	found := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[1]
		if name != assetName && name != "*"+assetName {
			continue
		}
		if len(fields) != 2 || !isHexSHA256(fields[0]) {
			return "", fmt.Errorf("malformed SHA256SUMS entry for %s", assetName)
		}
		matched = strings.ToLower(fields[0])
		found++
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read SHA256SUMS: %w", err)
	}
	if found == 0 {
		return "", fmt.Errorf("missing SHA256SUMS entry for %s", assetName)
	}
	if found > 1 {
		return "", fmt.Errorf("ambiguous SHA256SUMS entries for %s", assetName)
	}
	return matched, nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}
