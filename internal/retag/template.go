// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

// Package retag renders destination tags.
package retag

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
)

var validTag = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)

const defaultBase36EpochWidth = 7
const maxBase36EpochWidth = 128 // OCI tag length limit

func base36(n int64) string { return strconv.FormatInt(n, 36) }

func base36Pad(widthOrEpoch int64, explicitEpoch ...int64) (string, error) {
	width, epoch := int64(defaultBase36EpochWidth), widthOrEpoch
	if len(explicitEpoch) == 1 {
		width, epoch = widthOrEpoch, explicitEpoch[0]
	}
	encoded := base36(epoch)
	if int64(len(encoded)) > width {
		return "", fmt.Errorf("epoch %d exceeds %d base36 digits", epoch, width)
	}
	return strings.Repeat("0", int(width)-len(encoded)) + encoded, nil
}

// Template is a restricted Go template for destination tags.
type Template struct {
	template *template.Template
	selector *regexp.Regexp
	groups   []string
}

// Parse validates a retag template and its selector's named capture groups.
func Parse(text, selectorPattern string) (*Template, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("template is required")
	}
	epochFuncs := template.FuncMap{"base36": base36, "base36pad": base36Pad}
	t, err := template.New("retag").Option("missingkey=error").Funcs(epochFuncs).Parse(text)
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	out := &Template{template: t}
	if selectorPattern != "" {
		out.selector, err = regexp.Compile(selectorPattern)
		if err != nil {
			return nil, fmt.Errorf("compile selector regex: %w", err)
		}
	}
	for _, node := range t.Tree.Root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
		case *parse.ActionNode:
			if len(n.Pipe.Cmds) != 1 || len(n.Pipe.Decl) != 0 {
				return nil, fmt.Errorf("template pipelines and variables are not supported")
			}
			args := n.Pipe.Cmds[0].Args
			if len(args) == 1 {
				field, ok := args[0].(*parse.FieldNode)
				if !ok {
					return nil, fmt.Errorf("unsupported template action %s", n)
				}
				if len(field.Ident) == 1 && field.Ident[0] == "Tag" {
					continue
				}
				if len(field.Ident) == 2 && field.Ident[0] == "Groups" {
					group := field.Ident[1]
					if out.selector == nil || out.selector.SubexpIndex(group) < 0 {
						return nil, fmt.Errorf("selector regex has no named group %q", group)
					}
					out.groups = append(out.groups, group)
					continue
				}
			}
			if len(args) == 2 {
				fn, ok := args[0].(*parse.IdentifierNode)
				field := epochField(args[1])
				if ok && (fn.Ident == "base36" && field != "" || fn.Ident == "base36pad" && field == "Epoch") {
					continue
				}
				if ok && fn.Ident == "base36pad" && field == "EpochMs" {
					return nil, fmt.Errorf("base36pad with .EpochMs requires an explicit width, for example {{ base36pad 9 .EpochMs }}")
				}
			}
			if len(args) == 3 {
				fn, ok := args[0].(*parse.IdentifierNode)
				if ok && fn.Ident == "base36pad" && epochField(args[2]) != "" {
					width, ok := args[1].(*parse.NumberNode)
					if !ok || !width.IsInt || width.Int64 < 1 || width.Int64 > maxBase36EpochWidth {
						return nil, fmt.Errorf("base36pad width must be an integer between 1 and %d", maxBase36EpochWidth)
					}
					continue
				}
			}
			return nil, fmt.Errorf("unsupported template action %s", n)
		default:
			return nil, fmt.Errorf("template control actions are not supported")
		}
	}
	return out, nil
}

func epochField(node parse.Node) string {
	if field, ok := node.(*parse.FieldNode); ok && len(field.Ident) == 1 {
		switch name := field.Ident[0]; name {
		case "Epoch", "EpochMs":
			return name
		}
	}
	return ""
}

// Render returns the destination tag.
func (t *Template) Render(tag string, start time.Time) (string, error) {
	if start.Unix() < 0 {
		return "", fmt.Errorf("epoch must be non-negative")
	}
	groups := make(map[string]string)
	if t.selector != nil {
		matches := t.selector.FindStringSubmatch(tag)
		if matches == nil {
			return "", fmt.Errorf("tag %q does not match selector regex", tag)
		}
		for i, name := range t.selector.SubexpNames() {
			if i > 0 && name != "" {
				if _, exists := groups[name]; !exists {
					groups[name] = matches[i]
				}
			}
		}
	}
	for _, group := range t.groups {
		if groups[group] == "" {
			return "", fmt.Errorf("named group %q is empty for tag %q", group, tag)
		}
	}
	data := struct {
		Tag     string
		Groups  map[string]string
		Epoch   int64
		EpochMs int64
	}{Tag: tag, Groups: groups, Epoch: start.Unix(), EpochMs: start.UnixMilli()}
	var result bytes.Buffer
	if err := t.template.Execute(&result, data); err != nil {
		return "", fmt.Errorf("render template for %q: %w", tag, err)
	}
	destination := result.String()
	if !validTag.MatchString(destination) {
		return "", fmt.Errorf("retag %q produces invalid OCI tag %q", tag, destination)
	}
	return destination, nil
}
