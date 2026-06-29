package handlers

import "time"

// SyncResponse represents the response for a synchronization task.
type SyncResponse struct {
	Provider         string        `json:"provider" example:"aws"`
	Status           string        `json:"status" example:"success"`
	VersionID        string        `json:"version_id" example:"40f61c03-ac82-4a74-a182-8bcdf027145a"`
	CandidatesStored int           `json:"candidates_stored" example:"1250"`
	Rejected         int           `json:"rejected" example:"98750"`
	Duration         time.Duration `json:"duration" swaggertype:"string" example:"45s"`
	Message          string        `json:"message" example:"Sync completed successfully"`
}

// MultiSyncResponse represents the response for multiple synchronization tasks.
type MultiSyncResponse struct {
	Results []SyncResponse `json:"results"`
}
