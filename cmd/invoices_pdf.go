package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

type invoicesPDFOptions struct {
	ID, Output string
	Overwrite  bool
}

func newInvoicesPDFCmd(deps cmdDeps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pdf <id> --output <path>",
		Short: "Save an invoice PDF",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInvoicesPDF(cmd.Context(), deps, parseInvoicesPDFOptions(cmd, args))
		},
	}
	cmd.SetErr(deps.stderr)
	cmd.Flags().String("output", "", "destination PDF path")
	cmd.Flags().Bool("overwrite", false, "replace an existing file")
	return cmd
}

func parseInvoicesPDFOptions(cmd *cobra.Command, args []string) invoicesPDFOptions {
	path, _ := cmd.Flags().GetString("output")
	overwrite, _ := cmd.Flags().GetBool("overwrite")
	return invoicesPDFOptions{ID: args[0], Output: path, Overwrite: overwrite}
}

func runInvoicesPDF(ctx context.Context, deps cmdDeps, opts invoicesPDFOptions) error {
	if strings.TrimSpace(opts.ID) == "" {
		return fmt.Errorf("invoice id is required")
	}
	if strings.TrimSpace(opts.Output) == "" {
		return fmt.Errorf("--output is required")
	}
	if info, err := os.Lstat(opts.Output); err == nil {
		if !opts.Overwrite {
			return fmt.Errorf("%s already exists: use --overwrite to replace it", opts.Output)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", opts.Output)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	cfg, err := deps.loadConfig()
	if err != nil {
		return err
	}
	if tok, err := deps.loadToken(cfg); err == nil {
		if err := requireInvoiceScope(tok, invoiceReadScopes...); err != nil {
			return err
		}
	}
	client, err := deps.newClient(cfg)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(opts.Output), ".mf-*.pdf.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = client.DownloadBillingPDF(ctx, opts.ID, tmp)
	if err == nil {
		err = validateInvoicePDF(tmp)
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if opts.Overwrite {
		err = os.Rename(tmp.Name(), opts.Output)
	} else {
		err = os.Link(tmp.Name(), opts.Output)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(deps.stdout, opts.Output)
	return err
}

func validateInvoicePDF(f *os.File) error {
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	var header [5]byte
	if _, err := f.ReadAt(header[:], 0); err != nil || string(header[:]) != "%PDF-" {
		return fmt.Errorf("download is not a PDF")
	}
	tail := make([]byte, min(size, 1024))
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil {
		return err
	}
	if !bytes.HasSuffix(bytes.TrimSpace(tail), []byte("%%EOF")) {
		return fmt.Errorf("incomplete PDF")
	}
	return nil
}
