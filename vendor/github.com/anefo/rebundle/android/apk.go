package android

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// check looks whether the APK has exactly the JavaScript that we can replace.
func check(file, asset string) (err error) {
	apk, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("open the finished app: %w", err)
	}
	defer func() { err = errors.Join(err, apk.Close()) }()
	isThere := false
	for _, entry := range apk.File {
		switch name := entry.Name; {
		case name == "assets/"+asset:
			isThere = true
		case name == "assets/app.manifest":
			return ErrExpoUpdates
		case strings.HasPrefix(name, "assets/") && slices.Contains([]string{".bundle", ".jsbundle"}, path.Ext(name)):
			return fmt.Errorf("%w: %s", ErrMoreInside, name)
		}
	}
	if !isThere {
		return ErrNoJavaScript
	}
	return nil
}

// isSignature is about the files of the oldest kind of signature. The new one comes later.
func isSignature(name string) bool {
	if path.Dir(name) != "META-INF" {
		return false
	}
	return name == "META-INF/MANIFEST.MF" || slices.Contains([]string{".SF", ".RSA", ".DSA", ".EC"}, path.Ext(name))
}

// replace copies an APK with another content for one file. It copies the others as they are,
// without unpacking them.
func replace(from, to, name string, content []byte) (err error) {
	apk, err := zip.OpenReader(from)
	if err != nil {
		return fmt.Errorf("open the finished app: %w", err)
	}
	defer func() { err = errors.Join(err, apk.Close()) }()
	file, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // in our own folder
	if err != nil {
		return fmt.Errorf("write the app: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	writer := zip.NewWriter(file)
	for _, entry := range apk.File {
		if isSignature(entry.Name) {
			continue
		}
		header := entry.FileHeader
		header.Extra = nil // room for the old place in the file
		var packed io.Reader
		if entry.Name == name {
			packed, err = pack(&header, content)
		} else {
			packed, err = entry.OpenRaw()
		}
		if err != nil {
			return fmt.Errorf("read %s of the app: %w", entry.Name, err)
		}
		target, err := writer.CreateRaw(&header)
		if err != nil {
			return fmt.Errorf("write %s of the app: %w", entry.Name, err)
		}
		if _, err := io.Copy(target, packed); err != nil { //nolint:gosec // it stays packed
			return fmt.Errorf("write %s of the app: %w", entry.Name, err)
		}
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("write the app: %w", err)
	}
	return nil
}

// pack stores or compresses the content, as the header says, and corrects the header.
func pack(header *zip.FileHeader, content []byte) (io.Reader, error) {
	packed := content
	if header.Method == zip.Deflate {
		var buffer bytes.Buffer
		writer, err := flate.NewWriter(&buffer, flate.BestSpeed)
		if err != nil {
			return nil, fmt.Errorf("compress: %w", err)
		}
		if _, err := writer.Write(content); err != nil {
			return nil, fmt.Errorf("compress: %w", err)
		}
		if err := writer.Close(); err != nil {
			return nil, fmt.Errorf("compress: %w", err)
		}
		packed = buffer.Bytes()
	}
	header.CRC32 = crc32.ChecksumIEEE(content)
	header.CompressedSize64, header.UncompressedSize64 = uint64(len(packed)), uint64(len(content))
	return bytes.NewReader(packed), nil
}

func (b Build) tool(name string) string {
	return filepath.Join(b.SDK, "build-tools", b.BuildTools, name)
}

// align moves the files to places from which Android can use them without unpacking.
func (b Build) align(ctx context.Context, from, to string, log io.Writer) error {
	pages := []string{"-p"}
	major, _, _ := strings.Cut(b.BuildTools, ".")
	if version, err := strconv.Atoi(major); err == nil && version >= 35 {
		pages = []string{"-P", "16"} // for devices with bigger pages, older versions cannot do that
	}
	if err := b.run(ctx, log, slices.Concat([]string{b.tool("zipalign")}, pages, []string{"4", from, to})...); err != nil {
		return fmt.Errorf("align the app: %w", err)
	}
	return nil
}

// sign uses the debug key that signed the finished app. Every such key has the same known
// password. We neither look for other keys nor ask for their passwords.
func (b Build) sign(ctx context.Context, finished, app string, log io.Writer) error {
	wanted, err := b.signers(ctx, finished, log)
	if err != nil {
		return err
	}
	keys := []string{filepath.Join(b.Module, "debug.keystore"), filepath.Join(b.Project, "debug.keystore")}
	if home, err := os.UserHomeDir(); err == nil {
		keys = append(keys, filepath.Join(home, ".android", "debug.keystore"))
	}
	for _, key := range keys {
		if _, err := os.Stat(key); err != nil {
			continue
		}
		err := b.run(ctx, log, b.tool("apksigner"), "sign", "--ks", key, "--ks-pass", "pass:android", "--key-pass", "pass:android", app)
		if ctx.Err() != nil {
			return fmt.Errorf("sign the app: %w", ctx.Err())
		}
		if err != nil {
			continue // it has the name of a debug key, but another password
		}
		got, err := b.signers(ctx, app, log)
		if err != nil {
			return err
		}
		if slices.Equal(got, wanted) {
			return nil
		}
	}
	return ErrOtherKey
}

var certificate = regexp.MustCompile(`certificate SHA-256 digest: ([0-9a-f]{64})`)

// signers checks the signature and returns who made it.
func (b Build) signers(ctx context.Context, app string, log io.Writer) ([]string, error) {
	var answer bytes.Buffer
	if err := b.run(ctx, io.MultiWriter(&answer, log), b.tool("apksigner"), "verify", "--print-certs", app); err != nil {
		return nil, fmt.Errorf("check the signature of the app: %w", err)
	}
	var found []string
	for _, match := range certificate.FindAllSubmatch(answer.Bytes(), -1) {
		found = append(found, string(match[1]))
	}
	slices.Sort(found)
	if found = slices.Compact(found); len(found) == 0 {
		return nil, fmt.Errorf("%w: apksigner does not say who signed it", ErrOtherKey)
	}
	return found, nil
}

// differences returns the names of the files that are not the same in both APKs. The
// signatures are never the same, because they can have the time in them.
func differences(one, other string) ([]string, error) {
	first, err := describe(one)
	if err != nil {
		return nil, err
	}
	second, err := describe(other)
	if err != nil {
		return nil, err
	}
	var names []string
	for name, what := range first {
		if second[name] != what {
			names = append(names, name)
		}
	}
	for name := range second {
		if _, isThere := first[name]; !isThere {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

type content struct {
	method uint16 // Android needs some files without compression
	size   uint64
	sum    uint32
}

func describe(file string) (found map[string]content, err error) {
	apk, err := zip.OpenReader(file)
	if err != nil {
		return nil, fmt.Errorf("open the app: %w", err)
	}
	defer func() { err = errors.Join(err, apk.Close()) }()
	found = map[string]content{}
	for _, entry := range apk.File {
		if !isSignature(entry.Name) {
			found[entry.Name] = content{method: entry.Method, size: entry.UncompressedSize64, sum: entry.CRC32}
		}
	}
	return found, nil
}
