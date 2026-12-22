package database

// YTSSetting stores the administrator's explicit choice across restarts.
type YTSSetting struct {
	ID     uint `gorm:"primaryKey"`
	Mirror string
}

func (d *DB) SavedYTSMirror() (string, error) {
	var row YTSSetting
	err := d.Where("id = ?", 1).Limit(1).Find(&row).Error
	return row.Mirror, err
}
func (d *DB) SaveYTSMirror(mirror string) error {
	return d.Save(&YTSSetting{ID: 1, Mirror: mirror}).Error
}
