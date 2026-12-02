package config

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// RateLimitInt prevents YAML decoding from truncating fractional limits.
type RateLimitInt int

func (n *RateLimitInt) UnmarshalYAML(node *yaml.Node) error {
	if node.ShortTag() != "!!int" {
		return fmt.Errorf("line %d: rate limit value must be an integer", node.Line)
	}
	var value int
	if err := node.Decode(&value); err != nil {
		return err
	}
	*n = RateLimitInt(value)
	return nil
}
