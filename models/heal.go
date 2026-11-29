package models

// HealRecord tracks self-heal attempts for one catalog item so that broken
// items are retried with backoff instead of on every run.
type HealRecord struct {
	ID              uint   `json:"id" gorm:"primaryKey"`
	ContentType     string `json:"content_type" gorm:"uniqueIndex:idx_heal_content,priority:1;not null"` // "movie" | "series"
	ContentID       uint   `json:"content_id" gorm:"uniqueIndex:idx_heal_content,priority:2;not null"`
	Title           string `json:"title"`
	Issues          string `json:"issues"` // comma-separated, as found at the last attempt
	Attempts        int    `json:"attempts"`
	LastAttemptUnix int64  `json:"last_attempt_unix"`
	NextAttemptUnix int64  `json:"next_attempt_unix" gorm:"index"`
	Healed          bool   `json:"healed"`
	LastResult      string `json:"last_result"`
}

func (HealRecord) TableName() string { return "heal_records" }
