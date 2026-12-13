// Command buckets prints the feature-flag bucket for each user id you pass on
// the command line (defaulting to the sample users). Use it to pick test users whose
// buckets sit just above/below the rollout percentage, so you know exactly who
// will flip when the rollout changes.
//
//	go run ./cmd/buckets              # the sample users
//	go run ./cmd/buckets alice zoe 42 # any ids you like
package main

import (
	"fmt"
	"os"
	"sort"

	appdb "usercounter/internal/db"
	"usercounter/internal/flags"
)

func main() {
	users := os.Args[1:]
	if len(users) == 0 {
		users = appdb.DemoUsers
	}

	type row struct {
		user   string
		bucket int
	}
	rows := make([]row, 0, len(users))
	for _, u := range users {
		rows = append(rows, row{u, flags.BucketFor(appdb.DefaultFlagKey, u)})
	}
	// Sort by bucket so it's easy to see who turns on at which percentage.
	sort.Slice(rows, func(i, j int) bool { return rows[i].bucket < rows[j].bucket })

	fmt.Printf("flag: %s\n", appdb.DefaultFlagKey)
	fmt.Printf("%-10s %-7s %s\n", "user", "bucket", "turns ON when rollout >")
	for _, r := range rows {
		fmt.Printf("%-10s %-7d %d%%\n", r.user, r.bucket, r.bucket)
	}
}
