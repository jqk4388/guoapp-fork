package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const cloudUpdateFormat = 1

var cloudUpdateStamp = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

var moduleFiles = []string{"manifest.json", "main.js"}

type moduleManifest struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	API     int    `json:"api"`
}

type cloudRelease struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Sig     string `json:"sig"`
	Path    string `json:"path"`
}

type cloudManifest struct {
	Format int                    `json:"format"`
	APIs   map[string]cloudRelease `json:"apis"`
}

func main() {
	generate := flag.Bool("generate", false, "生成新的 Ed25519 密钥对并输出")
	module := flag.String("module", "", "模块目录（含 manifest.json 与 main.js）")
	key := flag.String("key", "", "签名私钥（Base64 种子），或 @文件路径")
	out := flag.String("out", "cloud-update", "输出目录")
	flag.Parse()
	if *generate {
		publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fail(err)
		}
		fmt.Println("public:", base64.StdEncoding.EncodeToString(publicKey))
		fmt.Println("private:", base64.StdEncoding.EncodeToString(privateKey.Seed()))
		return
	}
	if *module == "" || *key == "" {
		fail(fmt.Errorf("需要 -module 与 -key"))
	}
	seed, err := readSeed(*key)
	if err != nil {
		fail(err)
	}
	if err = publish(*module, ed25519.NewKeyFromSeed(seed), *out); err != nil {
		fail(err)
	}
}

func readSeed(key string) ([]byte, error) {
	if strings.HasPrefix(key, "@") {
		raw, err := os.ReadFile(strings.TrimPrefix(key, "@"))
		if err != nil {
			return nil, err
		}
		key = string(raw)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil {
		seed, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(key))
	}
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("私钥无效：需要 %d 字节的 Base64 种子", ed25519.SeedSize)
	}
	return seed, nil
}

func publish(directory string, privateKey ed25519.PrivateKey, out string) error {
	raw, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if err != nil {
		return err
	}
	var manifest moduleManifest
	if err = json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	if manifest.ID == "" || manifest.Version == "" || manifest.API == 0 {
		return fmt.Errorf("模块清单缺少 id、version 或 api")
	}
	package_ := new(bytes.Buffer)
	archive := zip.NewWriter(package_)
	for _, name := range moduleFiles {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			return err
		}
		entry, err := archive.CreateHeader(&zip.FileHeader{
			Name:     name,
			Method:   zip.Store,
			Modified: cloudUpdateStamp,
		})
		if err != nil {
			return err
		}
		if _, err = entry.Write(data); err != nil {
			return err
		}
	}
	if err = archive.Close(); err != nil {
		return err
	}
	data := package_.Bytes()
	release := cloudRelease{
		Version: manifest.Version,
		SHA256:  digest(data),
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, data)),
		Path:    fmt.Sprintf("%s-%s.zip", manifest.ID, manifest.Version),
	}
	target := filepath.Join(out, "v1", "modules", manifest.ID)
	if err = os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(target, release.Path), data, 0o644); err != nil {
		return err
	}
	index, err := json.MarshalIndent(cloudManifest{
		Format: cloudUpdateFormat,
		APIs:   map[string]cloudRelease{fmt.Sprint(manifest.API): release},
	}, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(target, "latest.json"), append(index, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s %s -> %s\n", manifest.ID, manifest.Version, target)
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
