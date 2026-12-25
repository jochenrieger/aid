package covers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ImageLimit bounds one picture. It is the limit of the thumbnail route.
const ImageLimit = 512 << 10

const imageDirectory = "covers"

// imageName is the name of every picture AID stores: a digest of its bytes,
// so a new picture never shows as a cached old one.
var imageName = regexp.MustCompile(`^aid-cover-[0-9a-f]{32}\.(webp|jpg)$`)

var errImage = errors.New("image-unavailable")

// ValidName reports whether name is a picture of this store.
func ValidName(name string) bool { return imageName.MatchString(name) }

func validImage(data []byte, extension string) bool {
	switch extension {
	case ".jpg":
		return bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff})
	case ".webp":
		return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
	}
	return false
}

// images keeps the pictures in a directory of the private state directory, or
// in memory when that is empty.
type images struct {
	state  string
	memory map[string][]byte
}

func (i *images) path(name string) string { return filepath.Join(i.state, imageDirectory, name) }

func (i *images) put(data []byte) (string, error) {
	extension := ".jpg"
	if validImage(data, ".webp") {
		extension = ".webp"
	}
	if !validImage(data, extension) || len(data) > ImageLimit {
		return "", errImage
	}
	sum := sha256.Sum256(data)
	name := "aid-cover-" + hex.EncodeToString(sum[:16]) + extension
	if i.state == "" {
		i.memory[name] = bytes.Clone(data)
		return name, nil
	}
	if os.MkdirAll(i.path(""), 0o700) != nil {
		return "", errImage
	}
	temporary := i.path("new.tmp")
	err := os.WriteFile(temporary, data, 0o600)
	if err == nil {
		err = os.Rename(temporary, i.path(name))
	}
	if err != nil {
		os.Remove(temporary)
		return "", errImage
	}
	return name, nil
}

func (i *images) get(name string) ([]byte, string, error) {
	if !ValidName(name) {
		return nil, "", errImage
	}
	contentType := "image/jpeg"
	if strings.HasSuffix(name, ".webp") {
		contentType = "image/webp"
	}
	if i.state == "" {
		data, ok := i.memory[name]
		if !ok {
			return nil, "", errImage
		}
		return bytes.Clone(data), contentType, nil
	}
	file, err := os.Open(i.path(name))
	if err != nil {
		return nil, "", errImage
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, ImageLimit+1))
	if err != nil || len(data) > ImageLimit || !validImage(data, filepath.Ext(name)) {
		return nil, "", errImage
	}
	return data, contentType, nil
}

func (i *images) remove(name string) {
	if i.state == "" {
		delete(i.memory, name)
	} else if ValidName(name) {
		os.Remove(i.path(name))
	}
}
