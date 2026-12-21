package statements

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"
)

const (
	parallel = 4                // files read at once
	maxPaise = 10_000_000_000   // 10 crore rupees, the cap the SMS parser uses
	pdfLimit = 30 * time.Second // per extraction
)

// File is one uploaded statement.
type File struct {
	Name string
	Data []byte
}

type parsed struct {
	format string
	text   string // as extracted
	rows   []Row
	err    error
}

// readAll reads the files in parallel, one goroutine each; results keep the order of the files.
func readAll(ctx context.Context, files []File, formats []format, password, holder string) []parsed {
	out := make([]parsed, len(files))
	var g errgroup.Group
	g.SetLimit(parallel)
	for i, f := range files {
		g.Go(func() error {
			// A panic in a goroutine would take the whole server down, whatever the file holds.
			defer func() {
				if p := recover(); p != nil {
					out[i] = parsed{err: errors.New("this file could not be read")}
				}
			}()
			out[i] = read(ctx, f.Data, formats, password, holder)
			return nil
		})
	}
	_ = g.Wait() // errors are kept per file
	return out
}

// read tries each layout on a PDF or text statement and keeps the first that reads cleanly.
func read(ctx context.Context, data []byte, formats []format, password, holder string) parsed {
	pdf := bytes.HasPrefix(data, []byte("%PDF-"))
	if !pdf && !utf8.Valid(data) {
		return parsed{err: errors.New("upload a PDF, or the text taken from one")}
	}
	var problems []string
	for _, f := range formats {
		body := string(data)
		if pdf {
			var err error
			if body, err = pdfText(ctx, data, f.mode, password); err != nil {
				return parsed{err: err}
			}
		}
		rows, err := f.parse(body, holder)
		if err == nil {
			err = check(rows, time.Now())
		}
		if err == nil {
			return parsed{format: f.name, text: body, rows: rows}
		}
		problems = append(problems, f.name+": "+err.Error())
	}
	return parsed{err: errors.New(strings.Join(problems, "; "))}
}

// check rejects readings that cannot be real, whatever the layout.
func check(rows []Row, now time.Time) error {
	if len(rows) == 0 {
		return errors.New("no transactions found")
	}
	for _, r := range rows {
		if r.Paise <= 0 || r.Paise > maxPaise {
			return fmt.Errorf("an amount on %s is out of range", r.Date.Format("02-01-2006"))
		}
		if r.Date.After(now.Add(24 * time.Hour)) {
			return fmt.Errorf("a row is dated in the future (%s)", r.Date.Format("02-01-2006"))
		}
	}
	return nil
}

var errNoPDFTool = errors.New("this server cannot read PDFs (pdftotext is not installed): upload the text instead")

// pdfText runs poppler's pdftotext. The file is on disk only while it runs.
func pdfText(ctx context.Context, data []byte, mode, password string) (string, error) {
	tool, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", errNoPDFTool
	}
	tmp, err := os.CreateTemp("", "statement-*.pdf")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, pdfLimit)
	defer cancel()
	args := []string{mode, "-enc", "UTF-8"}
	if password != "" {
		args = append(args, "-upw", password)
	}
	var out, problem bytes.Buffer
	cmd := exec.CommandContext(ctx, tool, append(args, tmp.Name(), "-")...)
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		if strings.Contains(strings.ToLower(problem.String()), "password") {
			return "", errors.New("the PDF password is missing or wrong")
		}
		return "", errors.New("this PDF could not be read")
	}
	return out.String(), nil
}

// PDFText is a PDF's text as pdftotext reads it; mode is -raw or -layout. The password may be empty.
func PDFText(ctx context.Context, data []byte, mode, password string) (string, error) {
	return pdfText(ctx, data, mode, password)
}
