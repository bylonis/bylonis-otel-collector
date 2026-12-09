package bylonisingestauth

import (
	"bufio"
	"fmt"
	"strings"
	"time"
)

// OrgAttribute is the key under which the authenticated org is exposed in the
// auth data of the request context and the resource attribute stamped by the
// bylonis_org_stamp processor.
const OrgAttribute = "bylonis.org_id"

type keyEntry struct {
	name    string
	key     string
	org     string
	expires time.Time // zero = never
}

// parseKeys reads the key file. Each non-empty line that does not start with # is either:
//
//	key                                   (plain key, no org: the legacy format)
//	name<TAB>expires<TAB>key[<TAB>org_id] (expires is YYYY-MM-DD, or empty/"-" for never)
//
// Malformed lines are skipped and reported in the returned warnings; they are never accepted.
func parseKeys(data string) (entries []keyEntry, warnings []string) {
	sc := bufio.NewScanner(strings.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !strings.Contains(line, "\t") {
			if k := strings.TrimSpace(line); k != "" {
				entries = append(entries, keyEntry{key: k})
			}
			continue
		}
		f := strings.Split(line, "\t")
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		if len(f) < 3 || len(f) > 4 || f[2] == "" {
			warnings = append(warnings, fmt.Sprintf("line %d: expected name<TAB>expires<TAB>key[<TAB>org_id]", n))
			continue
		}
		e := keyEntry{name: f[0], key: f[2]}
		if f[1] != "" && f[1] != "-" {
			// The key is valid through the whole expiry day (UTC).
			t, err := time.Parse("2006-01-02", f[1])
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("line %d: invalid expiry date", n))
				continue
			}
			e.expires = t.Add(24 * time.Hour)
		}
		if len(f) == 4 {
			if strings.ContainsAny(f[3], " \r\n") {
				warnings = append(warnings, fmt.Sprintf("line %d: invalid org_id", n))
				continue
			}
			e.org = f[3]
		}
		entries = append(entries, e)
	}
	return entries, warnings
}
