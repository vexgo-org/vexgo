package asset

import (
	"io"

	"github.com/google/uuid"
	"github.com/vexgo-org/vexgo/backend/internal/model"
)

type Actor struct {
	ID   uint
	Role model.UserRole
}

type UploadResponse struct {
	Message     string    `json:"message" example:"File uploaded successfully"`
	PublicID    uuid.UUID `json:"assetPublicID" example:"01a15240-3847-71a4-b8bb-f8448ef3a952"`
	OriginalURL string    `json:"assetOriginalURL" example:"/api/assets/01a15240-3847-71a4-b8bb-f8448ef3a952/original"`
}

type OriginalContent struct {
	Reader io.ReadSeekCloser

	MIMEType string
	Filename string
}
