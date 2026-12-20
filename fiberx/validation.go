package fiberx

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
)

// BindAndValidate binds the request body into req and validates it. On failure it
// returns an *APIError (400 + public message + machine code, and a per-field
// `fields` array for validation) for the app's ErrorHandler to render; it does
// NOT write the response itself. Writing here and returning the JSON call's nil
// error silently defeated the caller's `if err != nil` guard, so the handler ran
// on invalid/zero-value input and overwrote the 400.
//
// The body must be application/json; anything else answers 415. Form, multipart
// and XML decoders ignore json tags, so they could set a field tagged `json:"-"`.
func BindAndValidate(c fiber.Ctx, v *validator.Validate, req any) error {
	mediaType, _, _ := strings.Cut(c.Get(fiber.HeaderContentType), ";")
	if !strings.EqualFold(strings.TrimSpace(mediaType), fiber.MIMEApplicationJSON) {
		return &APIError{Status: fiber.StatusUnsupportedMediaType, Code: "unsupported_media_type", Message: "the request body must be JSON"}
	}
	if err := c.Bind().JSON(req); err != nil {
		return &APIError{Status: fiber.StatusBadRequest, Code: "invalid_body", Message: "invalid request body"}
	}
	var errs []fieldFailure
	if err := validateAll(v, reflect.ValueOf(req), "", &errs); err != nil {
		return validationError(err)
	}
	if len(errs) > 0 {
		return failedFields(errs)
	}
	return nil
}

// fieldFailure is a validator error and the path, such as "[1]", from the
// body's root to the struct it was found in.
type fieldFailure struct {
	at  string
	err validator.FieldError
}

// validateAll validates every struct inside val, through pointers, slices,
// arrays and maps, and stops once maxFieldErrors failures are collected.
func validateAll(v *validator.Validate, val reflect.Value, at string, out *[]fieldFailure) error {
	for val.Kind() == reflect.Pointer || val.Kind() == reflect.Interface {
		if val.IsNil() {
			return nil
		}
		val = val.Elem()
	}
	switch val.Kind() {
	case reflect.Struct:
		err := v.Struct(val.Interface())
		if errs, ok := err.(validator.ValidationErrors); ok {
			for _, e := range errs {
				*out = append(*out, fieldFailure{at: at, err: e})
			}
			return nil
		}
		return err
	case reflect.Slice, reflect.Array:
		for i := 0; i < val.Len() && len(*out) < maxFieldErrors; i++ {
			if err := validateAll(v, val.Index(i), fmt.Sprintf("%s[%d]", at, i), out); err != nil {
				return err
			}
		}
	case reflect.Map:
		for it := val.MapRange(); it.Next() && len(*out) < maxFieldErrors; {
			if err := validateAll(v, it.Value(), fmt.Sprintf("%s[%v]", at, it.Key()), out); err != nil {
				return err
			}
		}
	}
	return nil
}

// maxFieldErrors bounds a validation report, and the work spent finding it.
const maxFieldErrors = 50

// NewValidator builds a validator whose field errors use json tag names.
func NewValidator() *validator.Validate {
	v := validator.New()
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name, _, _ := strings.Cut(fld.Tag.Get("json"), ",")
		if name == "-" {
			return ""
		}
		return name
	})
	return v
}

// validationError reports an error the validator could not turn into field
// failures, such as a value it cannot validate.
func validationError(err error) *APIError {
	return &APIError{Status: fiber.StatusBadRequest, Code: "validation_failed", Message: err.Error()}
}

// failedFields converts validator failures into an *APIError: `error` is the
// joined human sentence, `code` the stable "validation_failed", and `fields` one
// entry per failing field, named by its JSON path, so a client can attach the
// message to the right input instead of parsing the sentence.
func failedFields(errs []fieldFailure) *APIError {
	errs = errs[:min(len(errs), maxFieldErrors)]
	fields := make([]FieldError, 0, len(errs))
	msgs := make([]string, 0, len(errs))
	for _, f := range errs {
		human := humanizeTag(f.err.Tag())
		path := fieldPath(f.at, f.err)
		fields = append(fields, FieldError{Field: path, Code: f.err.Tag(), Message: human})
		msgs = append(msgs, fmt.Sprintf("%s: %s", path, human))
	}
	return &APIError{
		Status:  fiber.StatusBadRequest,
		Code:    "validation_failed",
		Message: strings.Join(msgs, ", "),
		Fields:  fields,
	}
}

// fieldPath is the validator's namespace without the root type's name, after
// the path to the struct: "items[1].name", or "[0].name" in an array body.
func fieldPath(at string, e validator.FieldError) string {
	_, inner, ok := strings.Cut(e.Namespace(), ".")
	if !ok {
		inner = e.Field()
	}
	if at == "" {
		return inner
	}
	return at + "." + inner
}

func humanizeTag(tag string) string {
	switch tag {
	case "required":
		return "required"
	case "email":
		return "must be a valid email address"
	case "min":
		return "value is too short"
	case "max":
		return "value is too long"
	case "oneof":
		return "must be one of the allowed values"
	default:
		return "invalid value"
	}
}
