package handlers

import (
	"io"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	novaApp "denova/internal/app"
	"denova/internal/hostdialog"
	"denova/internal/speech"
)

// Handlers owns HTTP request handlers and adapts requests to application services.
type Handlers struct {
	app             *novaApp.App
	directoryPicker hostdialog.DirectoryPicker
	pathRevealer    hostdialog.PathRevealer
	speechRequests  speech.Requests
}

// New creates a handler set bound to one application runtime.
func New(application *novaApp.App) *Handlers {
	return &Handlers{
		app:             application,
		directoryPicker: hostdialog.NewDirectoryPicker(),
		pathRevealer:    hostdialog.NewPathRevealer(),
	}
}

func readUploadedFile(c *app.RequestContext, maxBytes int64, requiredKey, tooLargeKey, readFailedKey string) (string, []byte, bool) {
	fileHeader, err := c.FormFile("file")
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, requiredKey)
		return "", nil, false
	}
	if fileHeader.Size > maxBytes {
		writeErrorKey(c, consts.StatusBadRequest, tooLargeKey)
		return "", nil, false
	}
	file, err := fileHeader.Open()
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, readFailedKey, "detail", err.Error())
		return "", nil, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, readFailedKey, "detail", err.Error())
		return "", nil, false
	}
	if int64(len(data)) > maxBytes {
		writeErrorKey(c, consts.StatusBadRequest, tooLargeKey)
		return "", nil, false
	}
	return fileHeader.Filename, data, true
}
