package cloudinit

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

const cloudConfigHeader = "#cloud-config"

var cloudConfigHeaderRe = regexp.MustCompile(`(?m)^#cloud-config[ \t]*$`)

// mergeUserData adds cloud-config documents to the first one. Lists are joined,
// and what comes later wins in the rest. Pasting one text after the other does
// not work: with two "runcmd" or "packages", only the last one counts.
func mergeUserData(docs ...string) (string, error) {
	out := &yaml.Node{Kind: yaml.MappingNode}
	for _, doc := range docs {
		node, err := parseUserData(doc)
		if err != nil {
			return "", err
		}
		if node != nil {
			mergeMapping(out, node)
		}
	}
	if len(out.Content) == 0 {
		return cloudConfigHeader + "\n", nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(out); err != nil {
		return "", err
	}
	return cloudConfigHeader + "\n" + buf.String(), nil
}

// parseUserData returns the top level of a cloud-config document, or nil if it
// says nothing. Any other text is a script, for the first boot.
func parseUserData(doc string) (*yaml.Node, error) {
	doc = strings.TrimSpace(doc)
	if strings.HasPrefix(doc, "#!") {
		return scriptUserData(doc), nil
	}
	declared := strings.HasPrefix(doc, cloudConfigHeader)
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(cloudConfigHeaderRe.ReplaceAllString(doc, "")), &root); err != nil {
		if declared {
			return nil, fmt.Errorf("the cloud-config is not valid YAML: %w", err)
		}
		return scriptUserData(doc), nil
	}
	switch {
	case len(root.Content) == 0 || root.Content[0].Tag == "!!null":
		return nil, nil
	case root.Content[0].Kind == yaml.MappingNode:
		return root.Content[0], nil
	case declared:
		return nil, errors.New("the cloud-config has no settings, only text")
	}
	return scriptUserData(doc), nil
}

func scriptUserData(script string) *yaml.Node {
	text := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
	shell := "sh"
	if first, _, _ := strings.Cut(script, "\n"); strings.HasPrefix(first, "#!") && strings.Contains(first, "bash") {
		shell = "bash"
	}
	body := text(script + "\n")
	body.Style = yaml.LiteralStyle
	command := &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{text(shell), text("-c"), body}}
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		text("runcmd"), {Kind: yaml.SequenceNode, Content: []*yaml.Node{command}},
	}}
}

// mergeMapping also joins the keys that src itself repeats.
func mergeMapping(dst, src *yaml.Node) {
	values := make(map[string]*yaml.Node, (len(dst.Content)+len(src.Content))/2)
	for j := 0; j+1 < len(dst.Content); j += 2 {
		values[dst.Content[j].Value] = dst.Content[j+1]
	}
	for i := 0; i+1 < len(src.Content); i += 2 {
		key, val := src.Content[i], src.Content[i+1]
		old := values[key.Value]
		switch {
		case old == nil || old.Tag == "!!null":
			if old != nil {
				*old = *val
			} else {
				dst.Content = append(dst.Content, key, val)
				values[key.Value] = val
			}
		case val.Tag == "!!null":
		case old.Kind == yaml.SequenceNode && val.Kind == yaml.SequenceNode:
			old.Content = append(old.Content, val.Content...)
		case old.Kind == yaml.MappingNode && val.Kind == yaml.MappingNode:
			mergeMapping(old, val)
		default:
			*old = *val
		}
	}
}
