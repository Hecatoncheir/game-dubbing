// Подготовка весов и библиотеки ONNX Runtime для Linux x86-64.
package models

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"game-dubbing/internal/activity"
)

type artifact struct {
	path, entry, sha string
}
type bundle struct {
	url   string
	files []artifact
}

const voiceURL = "https://huggingface.co/TigreGotico/voiceclonnx-openvoice-v2/resolve/18784f1ea6ad13cb527551c9eaca35ecce349fa0/"

func graph(url, name, digest string) bundle {
	return bundle{url + name, []artifact{{"openvoice-v2/" + name, "", digest}}}
}

var runtimeBundle = bundle{"https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime/1.32.0/microsoft.ml.onnxruntime.1.32.0.nupkg",
	[]artifact{{"runtime/libonnxruntime.so", "runtimes/linux-x64/native/libonnxruntime.so", "4213d6d8c42ac4754865849cb139d31fc39127db6a326babf90bbc81a6eb52fc"}}}
var encoderBundle = graph(voiceURL, "tone_ref_encoder.onnx", "3dd4918cab90e1acf7fa5c6f7539c27710e7a3cdfba550468c5ea49399178bf7")
var converterBundle = graph(voiceURL, "tone_converter.onnx", "7d7ee834c230037ead5cd6b64d44fcd842fbab5cd4cf6fe3ab381fad763325e9")
var watermarkBundle = graph("https://huggingface.co/codebucketsolutions/wavmark-onnx/resolve/4eb7998f31a20707bb5b4359c88597ef19468520/", "wavmark_embed.onnx", "2e4921b83236e10215dbcf9ac0d31ee5ebb19219417d62e997ff544e3f586d96")

// Зафиксированная версия RUAccent tiny2.1: классификатор пар «контекст, чтение».
const accentRepo = "https://huggingface.co/ruaccent/accentuator/resolve/b78ae5ea1e62beaf138bed1865cd8c3b0b5ca855/"
const accentURL = accentRepo + "nn/nn_omograph/tiny2.1/"

var accentBundles = []bundle{
	{accentURL + "model.onnx", []artifact{{"ruaccent/tiny2.1/model.onnx", "", "2f60ac3391b6ac2500792dc9125414c95767b6b3c49adb8472b7ab6574fe84e8"}}},
	{accentURL + "tokenizer.json", []artifact{{"ruaccent/tiny2.1/tokenizer.json", "", "d39943ce113bf88db2556a096c7929080b8c6afedfeefa7e3c3c736ac1eb0090"}}},
	{accentRepo + "dictionary/accents.json.gz", []artifact{{"ruaccent/accents.json.gz", "", "aa460ebba90de00fbbf3d41d121961f605b98667e45efb7920f127473b15515e"}}},
	{accentRepo + "dictionary/omographs.json.gz", []artifact{{"ruaccent/omographs.json.gz", "", "04a9e81c68d65f65ba493fe0110f99e79087548c2beeec3032e2b66e28706f36"}}},
}

func Accent(ctx context.Context) (string, error) {
	return speechBundles(WithDevice(ctx, CPU), append([]bundle{runtimeBundle}, accentBundles...)...)
}

func digest(path string) string { return checkDigest(context.Background(), path) }

func checkDigest(ctx context.Context, path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	report := activity.CheckReporter(ctx)
	if report == nil {
		if _, err = io.Copy(h, f); err != nil {
			return ""
		}
	} else {
		info, err := f.Stat()
		if err != nil {
			return ""
		}
		var done int64
		for {
			if ctx.Err() != nil {
				return ""
			}
			n, err := io.CopyN(h, f, 8<<20)
			done += n
			report("", min(1, float64(done)/float64(max(1, info.Size()))))
			if err == io.EOF {
				break
			}
			if err != nil {
				return ""
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func install(root string, a artifact, src io.Reader) error {
	path := filepath.Join(root, a.path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), src)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != a.sha {
		return fmt.Errorf("не совпала SHA-256 для %s", a.path)
	}
	return os.Rename(tmp.Name(), path)
}

func prepare(ctx context.Context, root string, b bundle) error {
	var missing []artifact
	for _, a := range b.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if digest(filepath.Join(root, a.path)) != a.sha {
			missing = append(missing, a)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	activity.Printf(ctx, "Загрузка %s\n", b.url)
	client := http.Client{Timeout: 20 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", b.url, resp.Status)
	}
	if missing[0].entry == "" {
		return install(root, missing[0], resp.Body)
	}
	tmp, err := os.CreateTemp(root, ".archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, resp.Body)
	if err != nil {
		return err
	}
	z, err := zip.NewReader(tmp, n)
	if err != nil {
		return err
	}
	for _, a := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := z.Open(a.entry)
		if err != nil {
			return err
		}
		err = install(root, a, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func cacheDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "dispatch-dub"), nil
}

func Root() (string, error) {
	root, err := cacheDir()
	if err != nil {
		return "", err
	}
	return root, os.MkdirAll(root, 0755)
}

func VoiceEncoder(ctx context.Context) (string, error) {
	return speechBundles(ctx, runtimeFor(ctx), encoderBundle)
}

func OpenVoice(ctx context.Context) (string, error) {
	return speechBundles(ctx, runtimeFor(ctx), encoderBundle, converterBundle, watermarkBundle)
}

func speechBundles(ctx context.Context, bundles ...bundle) (string, error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return "", fmt.Errorf("этот комплект ONNX Runtime предназначен для Linux x86-64")
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	if DeviceFrom(ctx) == GPU {
		if !CUDAInstalled() {
			return "", fmt.Errorf("%w: для озвучки на GPU установите библиотеки CUDA 13 или выберите CPU", ErrDeviceUnavailable)
		}
		if !libraryAvailable(cudnnLib) {
			bundles = append(bundles, cudnnBundle)
		}
	}
	for _, b := range bundles {
		if err := prepare(ctx, root, b); err != nil {
			return "", err
		}
	}
	return root, nil
}
