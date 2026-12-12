// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"fmt"
	"strings"

	"github.com/xogium/skywave/internal/codec"
)

// FromTags returns the metadata tags give: the song, "Artist - Title",
// and the fields artist, title, album, year, from the four digits that
// start the date, genre, isrc and label. Its names are fixed and valid,
// so it fails only if the limits change below seven fields.
func FromTags(tags codec.Tags) (*Block, error) {
	var f Fields
	year := ""
	if len(tags.Date) >= 4 && strings.Trim(tags.Date[:4], "0123456789") == "" {
		year = tags.Date[:4]
	}
	for _, kv := range [...][2]string{
		{FieldArtist, tags.Artist}, {FieldTitle, tags.Title}, {"album", tags.Album},
		{"year", year}, {"genre", tags.Genre}, {"isrc", tags.ISRC}, {"label", tags.Label},
	} {
		if kv[1] == "" {
			continue
		}
		if err := f.Set(kv[0], kv[1]); err != nil {
			return nil, fmt.Errorf("the stream's tags could not be kept: %w", err)
		}
	}
	song, _ := tags.Song() // Empty when neither artist nor title is given.
	return NewEntry(song, &f), nil
}
