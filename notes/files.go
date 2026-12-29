package notes

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The files below are beside the notes, in folders of their own, and need no lease.

// MakeFolder makes a folder, or finds it there already.
func (s *Store) MakeFolder(ctx context.Context, folder string) error {
	response, err := s.request(ctx, "MKCOL", folder, nil, nil)
	if err != nil {
		return err
	}
	// rclone answers 201 for a folder that is there already; WebDAV's own
	// answer is 405.
	return closeResponse(response, http.StatusCreated, http.StatusMethodNotAllowed)
}

// Write writes one file, or replaces it.
func (s *Store) Write(ctx context.Context, path string, body io.Reader, contentType string) error {
	response, err := s.request(ctx, http.MethodPut, path, body, http.Header{"Content-Type": {contentType}})
	if err != nil {
		return err
	}
	return closeResponse(response, http.StatusCreated, http.StatusNoContent)
}

// RemoveFolder removes a folder and all it holds.
func (s *Store) RemoveFolder(ctx context.Context, folder string) error {
	response, err := s.request(ctx, http.MethodDelete, folder, nil, nil)
	if err != nil {
		return err
	}
	return closeResponse(response, http.StatusNoContent, http.StatusOK)
}

// Sizes gives the size of everything below a folder, by its path. A folder's own size is 0. What
// it cannot read is an error, never an empty folder.
func (s *Store) Sizes(ctx context.Context, folder string) (map[string]int64, error) {
	response, err := s.request(ctx, "PROPFIND", folder, nil, http.Header{"Depth": {"infinity"}})
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusMultiStatus {
		return nil, closeResponse(response, http.StatusMultiStatus)
	}
	var listing struct {
		Responses []struct {
			Href       string     `xml:"href"`
			Length     string     `xml:"propstat>prop>getcontentlength"`
			Collection []struct{} `xml:"propstat>prop>resourcetype>collection"`
		} `xml:"response"`
	}
	decodeErr := xml.NewDecoder(io.LimitReader(response.Body, 64<<20)).Decode(&listing)
	if err := errors.Join(decodeErr, closeResponse(response, http.StatusMultiStatus)); err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	listed := false
	for _, entry := range listing.Responses {
		location, err := url.Parse(entry.Href)
		if err != nil {
			return nil, fmt.Errorf("read the listing of %s: %w", folder, err)
		}
		if location.Path == folder {
			listed = true
			continue
		}
		if !strings.HasPrefix(location.Path, folder) {
			return nil, fmt.Errorf("the listing of %s names %s", folder, location.Path)
		}
		var size int64
		if entry.Length != "" || len(entry.Collection) == 0 {
			if size, err = strconv.ParseInt(entry.Length, 10, 64); err != nil || size < 0 {
				return nil, fmt.Errorf("the listing of %s gives %s a size of %q", folder, location.Path, entry.Length)
			}
		}
		sizes[location.Path] = size
	}
	if !listed {
		return nil, fmt.Errorf("the listing of %s does not name it", folder)
	}
	return sizes, nil
}
