package config

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
)

var (
	envRef  = regexp.MustCompile(`\$\$\{|\$\{[^}]*\}?`)
	envName = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// expandEnv replaces ${NAME} in every string of v with the value of that
// environment variable. $${ gives a literal ${. The path of v in the
// configuration goes into the errors, which never contain a value.
func expandEnv(v reflect.Value, path string) error {
	switch v.Kind() {
	case reflect.String:
		s, err := expandString(v.String())
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		v.SetString(s)
	case reflect.Pointer:
		if !v.IsNil() {
			return expandEnv(v.Elem(), path)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
			if err := expandEnv(v.Field(i), strings.TrimPrefix(path+"."+key, ".")); err != nil {
				return err
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			if err := expandEnv(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			elem := reflect.New(v.Type().Elem()).Elem() // map values cannot be set in place
			elem.Set(v.MapIndex(key))
			if err := expandEnv(elem, fmt.Sprintf("%s.%v", path, key)); err != nil {
				return err
			}
			v.SetMapIndex(key, elem)
		}
	}
	return nil
}

func expandString(s string) (string, error) {
	var err error
	out := envRef.ReplaceAllStringFunc(s, func(ref string) string {
		if ref == "$${" {
			return "${"
		}
		m := envName.FindStringSubmatch(ref)
		if m == nil {
			// Does not show the text, which can be part of a password.
			err = errors.New("invalid environment variable reference, expected ${NAME}; write $${ for a literal ${")
			return ""
		}
		value, ok := os.LookupEnv(m[1])
		if !ok {
			err = fmt.Errorf("environment variable %s is not set", m[1])
		}
		return value
	})
	return out, err
}
