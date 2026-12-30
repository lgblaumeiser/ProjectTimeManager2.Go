package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"sigs.k8s.io/yaml"
)

func convert(input []byte) ([]byte, error) {
	result, err := yaml.YAMLToJSONStrict(input)
	if err != nil {
		return nil, err
	}
	return append(result, '\n'), nil
}

func update(yamlPath, jsonPath string, check bool) error {
	input, err := os.ReadFile(yamlPath)
	if err != nil {
		return err
	}
	result, err := convert(input)
	if err != nil {
		return err
	}
	if check {
		current, err := os.ReadFile(jsonPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(result, current) {
			return fmt.Errorf("%s is out of date", jsonPath)
		}
		return nil
	}
	return os.WriteFile(jsonPath, result, 0644)
}

func main() {
	check := flag.Bool("check", false, "check generated JSON")
	input := flag.String("yaml", "internal/httpapi/swagger/spec.yaml", "source YAML")
	output := flag.String("json", "internal/httpapi/swagger/spec.json", "generated JSON")
	flag.Parse()
	if err := update(*input, *output, *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
