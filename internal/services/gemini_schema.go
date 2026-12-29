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
var QuizSchema = fields(Object{"questions": arrayOf(fields(Object{
	"question": textField, "options": arrayOf(textField), "correctAnswer": intField, "explanation": textField,
}, "question", "options", "correctAnswer", "explanation"))}, "questions")
var rankSchema = fields(Object{"picks": arrayOf(fields(Object{"index": intField, "reason": textField}, "index", "reason"))}, "picks")
var searchSchema = fields(Object{
	"type": textField, "language": textField, "country": textField, "genre": textField, "actor": textField,
	"director": textField, "certificate": textField, "similar": textField, "runtime": intField, "year": intField,
	"decade": intField, "hidden": boolField, "gentler": boolField,
})
