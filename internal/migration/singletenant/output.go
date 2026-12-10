package singletenant

import (
	"os"
	"sort"
	"strings"
)

// sortedKeys 返回稳定的 key 顺序，保证输出可对比。
func sortedKeys(counts map[string]int64) []string {
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// retrieveDrivers 读取 RETRIEVE_DRIVER（逗号分隔）为集合。
func retrieveDrivers() map[string]bool {
	drivers := map[string]bool{}
	for _, part := range strings.Split(os.Getenv("RETRIEVE_DRIVER"), ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part != "" {
			drivers[part] = true
		}
	}
	return drivers
}
