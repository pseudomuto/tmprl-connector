package ctl

import (
	"fmt"
	"io"
	"text/tabwriter"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"sigs.k8s.io/yaml"
)

// printResult writes msg to w in format: "json" and "yaml" render the whole
// message (fields at their zero value left out), and "table" calls table to
// fill an aligned table.
//
//nolint:unused // used by the commands the following tasks add.
func printResult(w io.Writer, format string, msg proto.Message, table func(*tabwriter.Writer)) error {
	switch format {
	case formatTable:
		tw := newTable(w)
		table(tw)
		return flush(tw)
	case formatJSON, formatYAML:
		data, err := protojson.MarshalOptions{Multiline: true, EmitUnpopulated: false}.Marshal(msg)
		if err != nil {
			return fmt.Errorf("encoding the response as JSON: %w", err)
		}

		if format == formatYAML {
			if data, err = yaml.JSONToYAML(data); err != nil {
				return fmt.Errorf("encoding the response as YAML: %w", err)
			}
		}

		if _, err := w.Write(append(data, '\n')); err != nil {
			return fmt.Errorf("writing the response: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unknown output format %q: use table, json, or yaml", format)
	}
}

// newTable returns the writer every table uses, so columns line up the same
// way everywhere.
func newTable(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
}

func flush(tw *tabwriter.Writer) error {
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("writing the table: %w", err)
	}
	return nil
}
