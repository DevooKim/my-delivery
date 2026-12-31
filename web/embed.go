// Package web은 빌드 과정이 없는 화면 파일을 바이너리에 담는다.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

var Static, _ = fs.Sub(files, "static")
