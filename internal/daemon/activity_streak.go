package daemon

import "time"

type activityStreak struct {
	Count int    `json:"count"`
	State string `json:"state"`
}

// calculateActivityStreak treats tracked actions, token use, and commits as
// productive activity. One isolated missed day is a freeze day and preserves
// the streak; two consecutive missed days reset it to zero.
func calculateActivityStreak(activityDaily, usageDaily, commitDaily []map[string]any, today time.Time) activityStreak {
	active := map[string]bool{}
	addPositiveDays := func(rows []map[string]any, field string) {
		for _, row := range rows {
			day, _ := row["d"].(string)
			if day != "" && positiveNumber(row[field]) {
				active[day] = true
			}
		}
	}
	addPositiveDays(activityDaily, "count")
	addPositiveDays(usageDaily, "tok")
	addPositiveDays(commitDaily, "count")

	todayKey := today.Format("2006-01-02")
	yesterdayKey := today.AddDate(0, 0, -1).Format("2006-01-02")
	state := "reset"
	if active[todayKey] {
		state = "active"
	} else if active[yesterdayKey] {
		state = "frozen"
	}

	count, missed := 0, 0
	cursor := today
	for range 366 {
		if active[cursor.Format("2006-01-02")] {
			count++
			missed = 0
		} else {
			missed++
			if missed >= 2 {
				break
			}
		}
		cursor = cursor.AddDate(0, 0, -1)
	}
	if state == "reset" {
		count = 0
	}
	return activityStreak{Count: count, State: state}
}

func positiveNumber(v any) bool {
	switch n := v.(type) {
	case int:
		return n > 0
	case int64:
		return n > 0
	case float64:
		return n > 0
	default:
		return false
	}
}
