// fpkfix：修正 fnpack 在 Windows 上产出的 .fpk 权限位。
// Windows 文件系统没有执行位，fnpack 打出的 cmd/* 与内层 bin/fnsearch 均为 0666，
// 这里统一改为 0755（脚本与可执行文件），其余文件 0644，目录 0755。
// 用法：go run .temp/fpkfix/main.go <in.fpk> <out.fpk>
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"strings"
)

func modeFor(name string, tf byte) int64 {
	if tf == tar.TypeDir {
		return 0o755
	}
	if tf != tar.TypeReg {
		return 0o644
	}
	if strings.HasPrefix(name, "cmd/") || strings.HasPrefix(name, "bin/") {
		return 0o755
	}
	return 0o644
}

func fixInner(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		h.Mode = modeFor(h.Name, h.Typeflag)
		h.Uname, h.Gname = "", ""
		h.Uid, h.Gid = 0, 0
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "用法：fpkfix <in.fpk> <out.fpk>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		panic(err)
	}
	tr := tar.NewReader(zr)
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			panic(err)
		}
		if h.Name == "app.tgz" {
			body, err = fixInner(body)
			if err != nil {
				panic(err)
			}
			h.Size = int64(len(body))
		}
		// fnpack 会把外层 manifest 改写成 CRLF；统一恢复 LF，避免在 Linux 安装流程中带入 \r。
		if h.Name == "manifest" {
			body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
			h.Size = int64(len(body))
		}
		h.Mode = modeFor(h.Name, h.Typeflag)
		h.Uname, h.Gname = "", ""
		h.Uid, h.Gid = 0, 0
		if err := tw.WriteHeader(h); err != nil {
			panic(err)
		}
		if _, err := tw.Write(body); err != nil {
			panic(err)
		}
		n++
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	if err := os.WriteFile(os.Args[2], out.Bytes(), 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("已修正 %d 个外层条目（含 app.tgz 内层）权限位 → %s\n", n, os.Args[2])
}
