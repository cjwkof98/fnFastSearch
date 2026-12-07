package model

import (
	"path"
	"strings"
	"time"
)

// ChangeOp 采集层产生的一次变更类型。
type ChangeOp uint8

const (
	OpUpsert ChangeOp = iota // 新建或更新（含改名后的新路径）
	OpRemove                 // 删除（含改名前的旧路径）
)

// Change 是采集层（扫描/监听/对账）向索引层输出的最小事件单元。
// Path 已 filepath.Clean；Name 为叶名；Parent 为父目录路径（顶层目录的 Parent 为 "/")。
type Change struct {
	Op     ChangeOp
	Path   string
	Name   string
	Parent string
	IsDir  bool
	Size   int64
	Mtime  int64 // Unix 秒
}

// Entry 是索引中的一行，与 entries 表一一对应。
type Entry struct {
	Path   string
	Name   string
	Parent string
	IsDir  bool
	Size   int64
	Mtime  int64
}

// ModTime 便捷转换，供 API 层展示用。
func (e Entry) ModTime() time.Time { return time.Unix(e.Mtime, 0) }

// ToEntry 把采集事件转成索引行（OpRemove 的 Change 字段不完整，勿用此转换）。
func (c Change) ToEntry() Entry {
	return Entry{Path: c.Path, Name: c.Name, Parent: c.Parent, IsDir: c.IsDir, Size: c.Size, Mtime: c.Mtime}
}

// ---- 类型分类（v0.1 侧栏筛选） ----
//
// Kind 取值：dir / doc / img / vid / aud / arc / oth。
// 落库（entries.kind）与 API 展示共用此函数，保证口径一致。

var kindExts = map[string]string{
	// 文档
	"pdf": "doc", "doc": "doc", "docx": "doc", "xls": "doc", "xlsx": "doc", "xlsm": "doc",
	"ppt": "doc", "pptx": "doc", "txt": "doc", "md": "doc", "csv": "doc", "rtf": "doc",
	"odt": "doc", "ods": "doc", "odp": "doc", "epub": "doc", "mobi": "doc", "log": "doc",
	"json": "doc", "xml": "doc", "yaml": "doc", "yml": "doc", "ini": "doc", "conf": "doc", "toml": "doc",
	// 图片
	"jpg": "img", "jpeg": "img", "png": "img", "gif": "img", "webp": "img", "bmp": "img",
	"svg": "img", "heic": "img", "heif": "img", "tif": "img", "tiff": "img", "ico": "img",
	"psd": "img", "ai": "img", "raw": "img",
	// 视频
	"mp4": "vid", "mkv": "vid", "avi": "vid", "mov": "vid", "wmv": "vid", "flv": "vid",
	"webm": "vid", "ts": "vid", "m4v": "vid", "mpg": "vid", "mpeg": "vid", "3gp": "vid",
	"rm": "vid", "rmvb": "vid",
	// 音频
	"mp3": "aud", "flac": "aud", "wav": "aud", "aac": "aud", "m4a": "aud",
	"ogg": "aud", "wma": "aud", "ape": "aud", "opus": "aud",
	// 压缩包
	"zip": "arc", "rar": "arc", "7z": "arc", "tar": "arc", "gz": "arc", "bz2": "arc",
	"xz": "arc", "zst": "arc", "iso": "arc", "cab": "arc", "tgz": "arc",
}

// KindOf 返回条目的侧栏类型；目录恒为 "dir"。
func KindOf(name string, isDir bool) string {
	if isDir {
		return "dir"
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	if ext == "" {
		return "oth"
	}
	if k, ok := kindExts[ext]; ok {
		return k
	}
	return "oth"
}
