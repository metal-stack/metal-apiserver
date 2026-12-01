package metal

import (
	"time"
)

// Base implements common fields for most basic entity types (not all).
type Base struct {
	ID          string    `json:"id,omitempty"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Created     time.Time `json:"created"`
	Changed     time.Time `json:"changed"`
	Generation  uint64    `json:"generation"`
}

// GetID returns the ID of the entity
func (b *Base) GetID() string {
	return b.ID
}

// SetID sets the ID of the entity
func (b *Base) SetID(id string) {
	b.ID = id
}

// GetChanged returns the last changed timestamp of the entity
func (b *Base) GetChanged() time.Time {
	return b.Changed
}

// GetCreated returns the creation timestamp of the entity
func (b *Base) GetCreated() time.Time {
	return b.Created
}

// GetGeneration returns the creation timestamp of the entity
func (b *Base) GetGeneration() uint64 {
	return b.Generation
}

func (b *Base) SetChanged(t time.Time) {
	b.Changed = t
}
