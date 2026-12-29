package services

// Explicit schemas keep provider responses compatible with the Go decoders.
func fields(props Object, required ...string) Object {
	s := Object{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}
func arrayOf(item Object) Object { return Object{"type": "array", "items": item} }

var textField = Object{"type": "string"}
var intField = Object{"type": "integer"}
var boolField = Object{"type": "boolean"}
var InsightSchema = fields(Object{"text": textField}, "text")

func fixedArray(item Object, size int) Object {
	return Object{"type": "array", "items": item, "minItems": size, "maxItems": size}
}

var QuizSchema = fields(Object{"questions": fixedArray(fields(Object{
	"question": textField, "options": fixedArray(textField, 4), "correctAnswer": Object{"type": "integer", "minimum": 0, "maximum": 3}, "explanation": textField,
}, "question", "options", "correctAnswer", "explanation"), 5)}, "questions")
var rankSchema = fields(Object{"picks": arrayOf(fields(Object{"index": intField, "reason": textField}, "index", "reason"))}, "picks")
var searchSchema = fields(Object{
	"type": textField, "language": textField, "country": textField, "genre": textField, "actor": textField,
	"director": textField, "certificate": textField, "similar": textField, "runtime": intField, "year": intField,
	"decade": intField, "hidden": boolField, "gentler": boolField,
})
