package localai

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	uvVersion = "0.11.14"
	uvURL     = "https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/uv-aarch64-apple-darwin.tar.gz"
	uvSHA256  = "4333af5c0730d94323a7819bbdf87ce92dd07fc857d67fff0059e0fca31b5c02"
)

// The same installer drives the managed GUI stream and headless CLI. Only the
// GUI captures child output. Nothing is installed into a system Python.
type installer struct {
	localAI
	stream         *transcript
	script, digest string
}

func (l localAI) installer(stream *transcript) (*installer, error) {
	if l.mock {
		return nil, errMock
	}
	if !l.supportsMLX {
		return nil, errors.New("MLX needs the native Apple silicon build of OkBrainCC.")
	}
	script, err := l.resource("local_ai.py")
	if err != nil {
		return nil, err
	}
	return &installer{l, stream, script, uvSHA256}, nil
}

func (i *installer) stage(id, text string) {
	if i.stream == nil {
		fmt.Println(text)
		return
	}
	i.stream.mu.Lock()
	defer i.stream.mu.Unlock()
	i.stream.flush()
	if id != "" {
		i.stream.step, i.stream.reason = stages[id], ""
	}
	i.stream.append(text + "\n")
}

func (i *installer) failure(err error) result {
	if errors.Is(err, context.Canceled) {
		return result{code: 1, cancelled: true}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return result{code: 1, timedOut: true}
	}
	if i.stream == nil {
		fmt.Fprintln(os.Stderr, "Local AI:", err)
	} else {
		fmt.Fprintln(i.stream, "Local AI:", err)
	}
	return result{code: 1}
}

func (i *installer) child(ctx context.Context, path string, args ...string) result {
	if ctx.Err() != nil {
		return interrupted(ctx)
	}
	cmd := i.command(path, args...)
	cmd.Env = append(cmd.Env, "UV_CACHE_DIR="+filepath.Join(i.root, "cache/uv"), "UV_PYTHON_INSTALL_DIR="+filepath.Join(i.root, "python"),
		"UV_NO_CONFIG=1", "UV_NO_PROGRESS=1", "UV_KEYRING_PROVIDER=disabled", "NO_COLOR=1")
	var writer io.Writer
	if i.stream != nil {
		cmd.Env = append(cmd.Env, "OKBRAINCC_SETUP_CONSOLE=1")
		writer = i.stream
	}
	if err := startChild(cmd, writer); err != nil {
		return i.failure(err)
	}
	r := wait(cmd, ctx)
	if ctx.Err() != nil {
		return interrupted(ctx)
	}
	return r
}

func (i *installer) install(ctx context.Context) result {
	i.stage("prepare", "Preparing the private runtime directory…")
	if ctx.Err() != nil {
		return interrupted(ctx)
	}
	if err := i.prepareRoot(); err != nil {
		return i.failure(err)
	}
	uv := filepath.Join(i.root, "uv-"+uvVersion)
	if !executable(uv) {
		if r := i.installUV(ctx, uv); !r.success() {
			return r
		}
	} else {
		i.stage("", "Using the existing pinned uv executable.")
	}
	if !executable(i.python()) {
		i.stage("python", "Preparing managed Python 3.12 and creating the private environment (may download Python)…")
		if r := i.child(ctx, uv, "venv", "--python", "3.12", "--managed-python", filepath.Join(i.root, "venv")); !r.success() {
			return r
		}
	} else {
		i.stage("", "Using the existing private Python environment.")
	}
	i.stage("packages", "Resolving and installing MLX LM and dependencies (downloads may take a few minutes)…")
	if r := i.child(ctx, uv, "pip", "install", "--python", i.python(), "--only-binary", ":all:",
		"mlx-lm==0.32.0", "mlx==0.32.3", "huggingface-hub"); !r.success() {
		return r
	}
	i.stage("metal", "Checking MLX on Metal…")
	return i.child(ctx, i.python(), "-I", "-u", i.script, "check")
}

func (i *installer) installUV(ctx context.Context, uv string) result {
	i.stage("downloadUV", "Downloading the pinned Astral uv executable (may take a few minutes)…")
	dir, err := os.MkdirTemp(i.root, ".uv.*")
	if err != nil {
		return i.failure(err)
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "uv.tar.gz")
	// Keep the system curl's proxy/certificate and HTTPS-only redirect behavior.
	r := i.child(ctx, i.curl, "--disable", "--fail", "--location", "--silent", "--show-error",
		"--proto", "=https", "--proto-redir", "=https", "--connect-timeout", "15", "--max-time", "300",
		"--output", archive, uvURL)
	if !r.success() {
		return r
	}
	i.stage("verifyUV", "Verifying the uv download checksum…")
	f, err := os.Open(archive)
	if err != nil {
		return i.failure(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, contextReader{ctx, f}); err != nil {
		return i.failure(err)
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != i.digest {
		return i.failure(errors.New("The uv download checksum did not match."))
	}
	i.stage("unpackUV", "Unpacking uv into the private runtime…")
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return i.failure(err)
	}
	temp := filepath.Join(dir, "uv")
	if err = unpack(contextReader{ctx, f}, temp); err != nil {
		return i.failure(err)
	}
	if ctx.Err() != nil {
		return interrupted(ctx)
	}
	if err = os.Rename(temp, uv); err != nil {
		return i.failure(err)
	}
	return result{}
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(b)
}

// Extract only the pinned archive's regular executable, never archive paths,
// links or permissions. Publish by rename after verification and a full write.
func unpack(archive io.Reader, temp string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return errors.New("uv executable not found in archive.")
		}
		if err != nil {
			return err
		}
		if header.Name != "uv-aarch64-apple-darwin/uv" {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 {
			return errors.New("Invalid uv executable in archive.")
		}
		out, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
}
