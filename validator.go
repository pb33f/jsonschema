package jsonschema

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pb33f/jsonschema/v6/kind"
	"golang.org/x/text/message"
)

// Validate checks v against the schema and returns a *ValidationError on failure.
func (sch *Schema) Validate(v any) error {
	return sch.validate(v, nil, nil)
}

// metaOptions is shared by all validators for one schema compilation.
// Ordinary instance validation does not need compiler state.
type metaOptions struct {
	regexpEngine RegexpEngine
	resources    map[jsonPointer]*resource
	assertVocabs bool
	vocabularies map[string]*Vocabulary
}

func (sch *Schema) validate(v any, meta *Schema, opts *metaOptions) error {
	vd := validator{
		v:          v,
		vloc:       make([]string, 0, 8),
		sch:        sch,
		scp:        &scope{sch: sch},
		uneval:     unevalFrom(v, sch, false),
		errors:     nil,
		boolResult: false,
		meta:       meta,
		opts:       opts,
	}
	if _, err := vd.validate(); err != nil {
		verr := err.(*ValidationError)
		var causes []*ValidationError
		if _, ok := verr.ErrorKind.(*kind.Group); ok {
			causes = verr.Causes
		} else {
			causes = []*ValidationError{verr}
		}
		return &ValidationError{
			SchemaURL:        sch.Location,
			InstanceLocation: nil,
			ErrorKind:        &kind.Schema{Location: sch.Location},
			Causes:           causes,
		}
	}

	return nil
}

type validator struct {
	v          any
	vloc       []string   // tokens since the last extension boundary
	prefix     *validator // immutable parent path across extension calls
	sch        *Schema
	scp        *scope
	uneval     *uneval
	errors     []*ValidationError
	limit      *ValidationError // depth stops traversal, numeric comparisons can remain undecided
	boolResult bool             // only validity is needed
	meta       *Schema          // active metaschema, which can change across resources
	opts       *metaOptions
}

func (vd *validator) validate() (*uneval, error) {
	if vd.scp.depth > 10000 {
		return nil, vd.error(&kind.DepthLimit{})
	}
	s := vd.sch
	v := vd.v

	// boolean --
	if s.Bool != nil {
		if *s.Bool {
			return vd.uneval, nil
		} else {
			return nil, vd.error(&kind.FalseSchema{})
		}
	}

	// check cycle --
	if scp := vd.scp.checkCycle(); scp != nil {
		return nil, vd.error(&kind.RefCycle{
			URL:              s.Location,
			KeywordLocation1: vd.scp.kwLoc(),
			KeywordLocation2: scp.kwLoc(),
		})
	}

	t := typeOf(v)
	if t == invalidType {
		return nil, vd.error(&kind.InvalidJsonValue{Value: v})
	}

	// type --
	if s.Types != nil && !s.Types.IsEmpty() {
		matched := s.Types.contains(t) || (s.Types.contains(integerType) && t == numberType && isInteger(v))
		if !matched {
			return nil, vd.error(&kind.Type{Got: t.String(), Want: s.Types.ToStrings()})
		}
	}

	// const --
	if s.Const != nil {
		ok, k := equals(v, *s.Const)
		if k != nil {
			return nil, vd.error(k)
		} else if !ok {
			return nil, vd.error(&kind.Const{Got: v, Want: *s.Const})
		}
	}

	// enum --
	if s.Enum != nil {
		var pending ErrorKind
		matched := false
		if s.Enum.types.contains(t) {
			for _, item := range s.Enum.Values {
				if equal, err := equals(v, item); equal {
					matched = true
					break
				} else if err != nil {
					// A later enum member can still establish a match.
					pending = err
				}
			}
		}
		if !matched {
			if pending != nil {
				return nil, vd.error(pending)
			}
			return nil, vd.error(&kind.Enum{Got: v, Want: s.Enum.Values})
		}
	}

	// format --
	if s.Format != nil {
		var err error
		if s.Format.Name == "regex" && vd.opts != nil && vd.opts.regexpEngine != nil {
			err = vd.opts.regexpEngine.validate(v)
		} else {
			err = s.Format.Validate(v)
		}
		if err != nil {
			return nil, vd.error(&kind.Format{Got: v, Want: s.Format.Name, Err: err})
		}
	}

	// $ref --
	if s.Ref != nil {
		err := vd.validateRef(s.Ref, "$ref")
		if s.DraftVersion < 2019 {
			return vd.uneval, err
		}
		if vd.addErr(err) {
			return nil, err
		}
	}

	// type specific validations --
	switch v := v.(type) {
	case map[string]any:
		vd.objValidate(v)
	case []any:
		vd.arrValidate(v)
	case string:
		vd.strValidate(v)
	case json.Number, float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		vd.numValidate(v)
	}

	if len(vd.errors) == 0 || !vd.boolResult {
		if s.DraftVersion >= 2019 && !vd.depthExceeded() {
			vd.validateRefs()
		}
		if !vd.depthExceeded() {
			vd.condValidate()
		}
		if len(s.Extensions) > 0 && !vd.depthExceeded() {
			vd.extValidate(v)
		}
		if s.DraftVersion >= 2019 && vd.limit == nil {
			vd.unevalValidate()
		}
	}

	// Sibling keywords form a conjunction. A definite mismatch decides it
	// even when another comparison could not represent its number.
	if vd.limit != nil && (len(vd.errors) == 0 || vd.depthExceeded()) {
		return nil, vd.limit
	}
	switch len(vd.errors) {
	case 0:
		return vd.uneval, nil
	case 1:
		return nil, vd.errors[0]
	default:
		verr := vd.error(&kind.Group{})
		verr.Causes = vd.errors
		return nil, verr
	}
}

// extValidate runs schema extensions against a heap copy of the validator, so
// that the validator itself never escapes and can live on the stack.
func (vd *validator) extValidate(v any) {
	// Allocate the handle and its shared state together, once per callback group.
	var extCtx struct {
		ctx   ValidatorContext
		state extensionState
	}
	extCtx.state.vd = *vd
	extCtx.ctx.extensionState = &extCtx.state
	for _, ext := range vd.sch.Extensions {
		ext.Validate(&extCtx.ctx, v)
		if extCtx.state.vd.depthExceeded() {
			break
		}
	}
	vd.limit = extCtx.state.vd.limit
	vd.errors = extCtx.state.vd.errors
}

func (vd *validator) objValidate(obj map[string]any) {
	s := vd.sch

	// minProperties --
	if s.MinProperties != nil {
		if len(obj) < *s.MinProperties {
			vd.addError(&kind.MinProperties{Got: len(obj), Want: *s.MinProperties})
		}
	}

	// maxProperties --
	if s.MaxProperties != nil {
		if len(obj) > *s.MaxProperties {
			vd.addError(&kind.MaxProperties{Got: len(obj), Want: *s.MaxProperties})
		}
	}

	// required --
	if len(s.Required) > 0 {
		if missing := vd.findMissing(obj, s.Required); missing != nil {
			vd.addError(&kind.Required{Missing: missing})
		}
	}

	if vd.boolResult && len(vd.errors) > 0 {
		return
	}

	// dependencies --
	for pname, dep := range s.Dependencies {
		if _, ok := obj[pname]; ok {
			switch dep := dep.(type) {
			case []string:
				if missing := vd.findMissing(obj, dep); missing != nil {
					vd.addError(&kind.Dependency{Prop: pname, Missing: missing})
				}
			case *Schema:
				if vd.addErr(vd.validateSelf(dep, "", false)) {
					return
				}
			}
		}
	}

	var additionalPros []string
	for pname, pvalue := range obj {
		if vd.boolResult && len(vd.errors) > 0 {
			return
		}
		evaluated := false

		// properties --
		if sch, ok := s.Properties[pname]; ok {
			evaluated = true
			if vd.addErr(vd.validateVal(sch, pvalue, pname)) {
				return
			}
		}

		// patternProperties --
		for regex, sch := range s.PatternProperties {
			if regex.MatchString(pname) {
				evaluated = true
				if vd.addErr(vd.validateVal(sch, pvalue, pname)) {
					return
				}
			}
		}

		if !evaluated && s.AdditionalProperties != nil {
			evaluated = true
			switch additional := s.AdditionalProperties.(type) {
			case bool:
				if !additional {
					if vd.boolResult {
						// the error discards the names, so the first one decides the result.
						vd.addError(&kind.AdditionalProperties{Properties: []string{pname}})
						return
					}
					additionalPros = append(additionalPros, pname)
				}
			case *Schema:
				if vd.addErr(vd.validateVal(additional, pvalue, pname)) {
					return
				}
			}
		}

		if evaluated {
			delete(vd.uneval.props, pname)
		}
	}
	if len(additionalPros) > 0 {
		// obj is a map, so sort the names to give the same message on every run.
		slices.Sort(additionalPros)
		vd.addError(&kind.AdditionalProperties{Properties: additionalPros})
	}

	if s.DraftVersion == 4 {
		return
	}

	// propertyNames --
	if s.PropertyNames != nil {
		for pname := range obj {
			sch, meta := vd.schemaFor(s.PropertyNames)
			if err := sch.validate(pname, meta, vd.opts); err != nil {
				if vd.addNestedError(err, s.PropertyNames.Location, &kind.PropertyNames{Property: pname}) {
					return
				}
			}
		}
	}

	if s.DraftVersion == 6 {
		return
	}

	// dependentSchemas --
	for pname, sch := range s.DependentSchemas {
		if _, ok := obj[pname]; ok {
			if vd.addErr(vd.validateSelf(sch, "", false)) {
				return
			}
		}
	}

	// dependentRequired --
	for pname, reqd := range s.DependentRequired {
		if _, ok := obj[pname]; ok {
			if missing := vd.findMissing(obj, reqd); missing != nil {
				vd.addError(&kind.DependentRequired{Prop: pname, Missing: missing})
			}
		}
	}
}

func (vd *validator) arrValidate(arr []any) {
	s := vd.sch

	// minItems --
	if s.MinItems != nil {
		if len(arr) < *s.MinItems {
			vd.addError(&kind.MinItems{Got: len(arr), Want: *s.MinItems})
		}
	}

	// maxItems --
	if s.MaxItems != nil {
		if len(arr) > *s.MaxItems {
			vd.addError(&kind.MaxItems{Got: len(arr), Want: *s.MaxItems})
		}
	}

	// uniqueItems --
	if s.UniqueItems && len(arr) > 1 {
		i, j, k := duplicates(arr)
		if k != nil {
			vd.addError(k)
		} else if i != -1 {
			vd.addError(&kind.UniqueItems{Duplicates: [2]int{i, j}})
		}
	}

	if s.DraftVersion < 2020 {
		evaluated := 0

		// items --
		switch items := s.Items.(type) {
		case *Schema:
			for i, item := range arr {
				if vd.addErr(vd.validateVal(items, item, strconv.Itoa(i))) {
					return
				}
			}
			evaluated = len(arr)
		case []*Schema:
			min := minInt(len(arr), len(items))
			for i, item := range arr[:min] {
				if vd.addErr(vd.validateVal(items[i], item, strconv.Itoa(i))) {
					return
				}
			}
			evaluated = min
		}

		// additionalItems --
		if s.AdditionalItems != nil {
			switch additional := s.AdditionalItems.(type) {
			case bool:
				if !additional && evaluated != len(arr) {
					vd.addError(&kind.AdditionalItems{Count: len(arr) - evaluated})
				}
			case *Schema:
				for i, item := range arr[evaluated:] {
					if vd.addErr(vd.validateVal(additional, item, strconv.Itoa(evaluated+i))) {
						return
					}
				}
			}
		}
	} else {
		evaluated := minInt(len(s.PrefixItems), len(arr))

		// prefixItems --
		for i, item := range arr[:evaluated] {
			if vd.addErr(vd.validateVal(s.PrefixItems[i], item, strconv.Itoa(i))) {
				return
			}
		}

		// items2020 --
		if s.Items2020 != nil {
			for i, item := range arr[evaluated:] {
				if vd.addErr(vd.validateVal(s.Items2020, item, strconv.Itoa(evaluated+i))) {
					return
				}
			}
		}
	}

	// contains --
	if s.Contains != nil {
		var pending pendingNumbers
		var errors []*ValidationError
		var matched []int

		for i, item := range arr {
			if err := vd.validateVal(s.Contains, item, strconv.Itoa(i)); err != nil {
				if pending.record(err) {
					if _, tracked := vd.uneval.items[i]; tracked {
						vd.uneval.markUncertain(strconv.Itoa(i), pending.err)
					}
					continue
				}
				if vd.stopOnLimit(err) {
					return
				}
				errors = append(errors, err.(*ValidationError))
			} else {
				matched = append(matched, i)
				if s.DraftVersion >= 2020 {
					delete(vd.uneval.items, i)
				}
			}
		}

		// Unknown matches matter only if they could cross a count boundary.
		if pending.err != nil {
			minimum := 1
			if s.MinContains != nil {
				minimum = *s.MinContains
			}
			maximum := len(arr)
			if s.MaxContains != nil {
				maximum = *s.MaxContains
			}
			known, possible := len(matched), len(matched)+pending.count
			canMatch := minimum <= maximum && known <= maximum && possible >= minimum
			if canMatch && (known < minimum || possible > maximum) {
				vd.limit = pending.err
				return
			}
		}

		// minContains --
		if s.MinContains != nil {
			if len(matched) < *s.MinContains {
				vd.addErrors(errors, &kind.MinContains{Got: matched, Want: *s.MinContains})
			}
		} else if len(matched) == 0 {
			vd.addErrors(errors, &kind.Contains{})
		}

		// maxContains --
		if s.MaxContains != nil {
			if len(matched) > *s.MaxContains {
				vd.addError(&kind.MaxContains{Got: matched, Want: *s.MaxContains})
			}
		}
	}
}

func (vd *validator) strValidate(str string) {
	s := vd.sch

	strLen := -1
	if s.MinLength != nil || s.MaxLength != nil {
		strLen = utf8.RuneCount([]byte(str))
	}

	// minLength --
	if s.MinLength != nil {
		if strLen < *s.MinLength {
			vd.addError(&kind.MinLength{Got: strLen, Want: *s.MinLength})
		}
	}

	// maxLength --
	if s.MaxLength != nil {
		if strLen > *s.MaxLength {
			vd.addError(&kind.MaxLength{Got: strLen, Want: *s.MaxLength})
		}
	}

	// pattern --
	if s.Pattern != nil {
		if !s.Pattern.MatchString(str) {
			vd.addError(&kind.Pattern{Got: str, Want: s.Pattern.String()})
		}
	}

	if s.DraftVersion == 6 {
		return
	}

	var err error

	// contentEncoding --
	var decoded []byte
	if s.ContentEncoding != nil {
		decoded, err = s.ContentEncoding.Decode(str)
		if err != nil {
			decoded = nil
			vd.addError(&kind.ContentEncoding{Want: s.ContentEncoding.Name, Err: err})
		}
	}

	if s.ContentEncoding == nil && s.ContentMediaType != nil {
		decoded = []byte(str)
	}

	var deserialized *any
	if decoded != nil && s.ContentMediaType != nil {
		if s.ContentSchema == nil {
			err = s.ContentMediaType.Validate(decoded)
		} else {
			var value any
			value, err = s.ContentMediaType.UnmarshalJSON(decoded)
			if err == nil {
				deserialized = &value
			}
		}
		if err != nil {
			vd.addError(&kind.ContentMediaType{
				Got:  decoded,
				Want: s.ContentMediaType.Name,
				Err:  err,
			})
		}
	}

	if deserialized != nil && s.ContentSchema != nil {
		sch, meta := vd.schemaFor(s.ContentSchema)
		if err = sch.validate(*deserialized, meta, vd.opts); err != nil {
			vd.addNestedError(err, s.Location, &kind.ContentSchema{})
		}
	}
}

func (vd *validator) numValidate(v any) {
	s := vd.sch

	if s.Minimum == nil && s.Maximum == nil &&
		s.ExclusiveMinimum == nil && s.ExclusiveMaximum == nil &&
		s.MultipleOf == nil {
		return
	}
	num, ok := new(big.Rat).SetString(fmt.Sprintf("%v", v))
	if !ok {
		vd.addError(&kind.LargeNumber{Value: v})
		return
	}

	// minimum --
	if s.Minimum != nil && num.Cmp(s.Minimum) < 0 {
		vd.addError(&kind.Minimum{Got: num, Want: s.Minimum})
	}

	// maximum --
	if s.Maximum != nil && num.Cmp(s.Maximum) > 0 {
		vd.addError(&kind.Maximum{Got: num, Want: s.Maximum})
	}

	// exclusiveMinimum
	if s.ExclusiveMinimum != nil && num.Cmp(s.ExclusiveMinimum) <= 0 {
		vd.addError(&kind.ExclusiveMinimum{Got: num, Want: s.ExclusiveMinimum})
	}

	// exclusiveMaximum
	if s.ExclusiveMaximum != nil && num.Cmp(s.ExclusiveMaximum) >= 0 {
		vd.addError(&kind.ExclusiveMaximum{Got: num, Want: s.ExclusiveMaximum})
	}

	// multipleOf
	if s.MultipleOf != nil {
		if q := new(big.Rat).Quo(num, s.MultipleOf); !q.IsInt() {
			vd.addError(&kind.MultipleOf{Got: num, Want: s.MultipleOf})
		}
	}
}

func (vd *validator) condValidate() {
	s := vd.sch

	// not --
	if s.Not != nil {
		// A negated schema never contributes evaluation annotations.
		negated := *vd
		negated.uneval = emptyUneval
		err := negated.validateSelf(s.Not, "", true)
		if vd.stopOnLimit(err) {
			return
		}
		if err == nil {
			vd.addError(&kind.Not{})
		}
	}

	// allOf --
	if len(s.AllOf) > 0 {
		var pending pendingNumbers
		var errors []*ValidationError
		for _, sch := range s.AllOf {
			if err := vd.validateSelf(sch, "", false); err != nil {
				if pending.record(err) {
					continue
				}
				if vd.stopOnLimit(err) {
					return
				}
				errors = append(errors, err.(*ValidationError))
				if vd.boolResult {
					break
				}
			}
		}
		if len(errors) != 0 {
			vd.addErrors(errors, &kind.AllOf{})
		} else if pending.err != nil {
			vd.limit = pending.err
			return
		}
	}

	// anyOf
	if len(s.AnyOf) > 0 {
		var matched bool
		var pending pendingNumbers
		var errors []*ValidationError
		for _, sch := range s.AnyOf {
			if err := vd.validateSelf(sch, "", false); err != nil {
				if pending.record(err) {
					continue
				}
				if vd.stopOnLimit(err) {
					return
				}
				errors = append(errors, err.(*ValidationError))
			} else {
				matched = true
				// for uneval, all schemas must be evaluated
				if vd.uneval.isEmpty() {
					break
				}
			}
		}
		if pending.err != nil && !matched {
			vd.limit = pending.err
			return
		}
		if !matched {
			vd.addErrors(errors, &kind.AnyOf{})
		}
	}

	// oneOf
	if len(s.OneOf) > 0 {
		var matched = -1
		var pending pendingNumbers
		var errors []*ValidationError
		for i, sch := range s.OneOf {
			if err := vd.validateSelf(sch, "", matched != -1); err != nil {
				if pending.record(err) {
					continue
				}
				if vd.stopOnLimit(err) {
					return
				}
				if matched == -1 {
					errors = append(errors, err.(*ValidationError))
				}
			} else {
				if matched == -1 {
					matched = i
				} else {
					// Two known matches already rule out exactly one.
					pending.err = nil
					vd.addError(&kind.OneOf{Subschemas: []int{matched, i}})
					break
				}
			}
		}
		if pending.err != nil {
			vd.limit = pending.err
			return
		}
		if matched == -1 {
			vd.addErrors(errors, &kind.OneOf{Subschemas: nil})
		}
	}

	// if, then, else --
	if s.If != nil {
		// A conditional with no constraints can only contribute annotations.
		if vd.uneval.isEmpty() && acceptsAll(s.Then) && acceptsAll(s.Else) {
			return
		}
		err := vd.validateSelf(s.If, "", true)
		if vd.stopOnLimit(err) {
			return
		}
		if err == nil {
			if s.Then != nil {
				vd.addErr(vd.validateSelf(s.Then, "", false))
			}
		} else if s.Else != nil {
			vd.addErr(vd.validateSelf(s.Else, "", false))
		}
	}
}

func acceptsAll(s *Schema) bool {
	return s == nil || (s.Bool != nil && *s.Bool)
}

func (vd *validator) checkUnevaluated(sch *Schema, value any, token string) bool {
	err := vd.validateVal(sch, value, token)
	if err == nil {
		return false
	}
	// If the fallback passes, its evaluation status cannot change the result.
	// A failure on an uncertain token still depends on the comparison.
	if pending := vd.uneval.uncertain[token]; pending != nil {
		if _, depth := err.(*ValidationError).ErrorKind.(*kind.DepthLimit); !depth {
			err = pending
		}
	}
	return vd.addErr(err)
}

func (vd *validator) unevalValidate() {
	s := vd.sch

	// unevaluatedProperties
	if obj, ok := vd.v.(map[string]any); ok && s.UnevaluatedProperties != nil {
		for pname := range vd.uneval.props {
			if pvalue, ok := obj[pname]; ok {
				if vd.checkUnevaluated(s.UnevaluatedProperties, pvalue, pname) {
					return
				}
			}
		}
		if vd.uneval.props != nil {
			vd.uneval.props = nil
		}
	}

	// unevaluatedItems
	if arr, ok := vd.v.([]any); ok && s.UnevaluatedItems != nil {
		for i := range vd.uneval.items {
			if vd.checkUnevaluated(s.UnevaluatedItems, arr[i], strconv.Itoa(i)) {
				return
			}
		}
		if vd.uneval.items != nil {
			vd.uneval.items = nil
		}
	}
}

// validation helpers --

// Keep unevalFrom at the call site so the compiler can inline child for each value.
func (vd *validator) child(sch *Schema, v any, vloc []string, scp *scope, unevaluated *uneval) validator {
	return validator{
		v:          v,
		vloc:       vloc,
		prefix:     vd.prefix,
		sch:        sch,
		scp:        scp,
		uneval:     unevaluated,
		boolResult: vd.boolResult,
		meta:       vd.meta,
		opts:       vd.opts,
	}
}

func (vd *validator) validateSelf(sch *Schema, refKw string, boolResult bool) error {
	scp := vd.scp.child(sch, refKw, vd.scp.depth)
	subvd := vd.child(sch, vd.v, vd.vloc, scp, unevalFrom(vd.v, sch, !vd.uneval.isEmpty()))
	subvd.boolResult = vd.boolResult || boolResult
	subvd.handleMeta()
	uneval, err := subvd.validate()
	if err == nil {
		vd.uneval.merge(uneval, nil)
	} else if !vd.uneval.isEmpty() && err.(*ValidationError).numericLimit() {
		// The entire branch may contribute annotations, even through a reference.
		vd.uneval.merge(subvd.uneval, err.(*ValidationError))
	}
	return err
}

func (vd *validator) validateVal(sch *Schema, v any, vtok string) error {
	scp := vd.scp.child(sch, "", vd.scp.depth+1)
	subvd := vd.child(sch, v, append(vd.vloc, vtok), scp, unevalFrom(v, sch, false))
	subvd.handleMeta()
	_, err := subvd.validate()
	return err
}

// During compilation a resource can select its own metaschema. Other
// subschemas keep the current dialect.
func (vd *validator) schemaFor(sch *Schema) (*Schema, *Schema) {
	if sch == vd.meta {
		if res := vd.opts.resources[jsonPointer(jsonPtr(vd.instanceLocation()))]; res != nil {
			meta := res.dialect.getSchema(vd.opts.assertVocabs, vd.opts.vocabularies)
			return meta, meta
		}
	}
	return sch, vd.meta
}

func (vd *validator) handleMeta() {
	vd.sch, vd.meta = vd.schemaFor(vd.sch)
}

// reference validation --

func (vd *validator) validateRef(sch *Schema, kw string) error {
	err := vd.validateSelf(sch, kw, false)
	if err != nil {
		verr := err.(*ValidationError)
		// The limit already identifies the failing schema and full instance path.
		// Wrapping it at each recursive reference would copy every path prefix.
		if _, depth := verr.ErrorKind.(*kind.DepthLimit); depth {
			return verr
		}
		// Keep distinct reference locations for numeric errors, but avoid
		// copying the path again when a recursive reference repeats.
		if _, wrapped := verr.ErrorKind.(*kind.Reference); wrapped && verr.numericLimit() {
			for cause := verr; len(cause.Causes) == 1; cause = cause.Causes[0] {
				if ref, ok := cause.ErrorKind.(*kind.Reference); ok && cause.SchemaURL == vd.sch.Location && ref.Keyword == kw && ref.URL == sch.Location {
					return cause
				}
			}
		}
		if vd.boolResult && !verr.numericLimit() {
			return verr
		}
		refErr := vd.detailedError(&kind.Reference{Keyword: kw, URL: sch.Location})
		if _, ok := verr.ErrorKind.(*kind.Group); ok {
			refErr.Causes = verr.Causes
		} else {
			refErr.Causes = append(refErr.Causes, verr)
		}
		return refErr
	}
	return nil
}

func (vd *validator) resolveRecursiveAnchor(fallback *Schema) *Schema {
	sch := fallback
	for scp := vd.scp; scp != nil; scp = scp.parent {
		if scp.sch.resource.RecursiveAnchor {
			sch = scp.sch
		}
	}
	return sch
}

func (vd *validator) resolveDynamicAnchor(name string, fallback *Schema) *Schema {
	sch := fallback
	for scp := vd.scp; scp != nil; scp = scp.parent {
		if dsch, ok := scp.sch.resource.dynamicAnchors[name]; ok {
			sch = dsch
		}
	}
	return sch
}

func (vd *validator) validateRefs() {
	// $recursiveRef --
	if sch := vd.sch.RecursiveRef; sch != nil {
		if sch.RecursiveAnchor {
			sch = vd.resolveRecursiveAnchor(sch)
		}
		if vd.addErr(vd.validateRef(sch, "$recursiveRef")) {
			return
		}
	}

	// $dynamicRef --
	if dref := vd.sch.DynamicRef; dref != nil {
		sch := dref.Ref // initial target
		if dref.Anchor != "" {
			// $dynamicRef includes anchor
			if sch.DynamicAnchor == dref.Anchor {
				// initial target has matching $dynamicAnchor
				sch = vd.resolveDynamicAnchor(dref.Anchor, sch)
			}
		}
		vd.addErr(vd.validateRef(sch, "$dynamicRef"))
	}
}

// error helpers --

func (vd *validator) instanceLocation() []string {
	if vd.prefix == nil {
		return slices.Clone(vd.vloc)
	}
	path := make([]string, vd.scp.depth)
	end := len(path)
	for part := vd; part != nil; part = part.prefix {
		end -= len(part.vloc)
		copy(path[end:], part.vloc)
	}
	return path
}

// Some applicators can decide their result even if a numeric comparison
// failed. Keep those failures separate from definite mismatches.
type pendingNumbers struct {
	err   *ValidationError
	count int
}

func (p *pendingNumbers) record(err error) bool {
	verr := err.(*ValidationError)
	if !verr.numericLimit() {
		return false
	}
	p.err = verr
	p.count++
	return true
}

// References and decoded content keep their diagnostic locations while
// forwarding an unresolved comparison to the enclosing applicator.
func (e *ValidationError) numericLimit() bool {
	for {
		switch e.ErrorKind.(type) {
		case *kind.LargeNumber:
			return true
		case *kind.Reference, *kind.ContentSchema, *kind.PropertyNames:
			if len(e.Causes) == 1 {
				e = e.Causes[0]
				continue
			}
		}
		return false
	}
}

func (vd *validator) depthExceeded() bool {
	if vd.limit == nil {
		return false
	}
	_, depth := vd.limit.ErrorKind.(*kind.DepthLimit)
	return depth
}

func isValidationLimit(k ErrorKind) bool {
	switch k.(type) {
	case *kind.DepthLimit, *kind.LargeNumber:
		return true
	}
	return false
}

func (vd *validator) error(kind ErrorKind) *ValidationError {
	if vd.boolResult && !isValidationLimit(kind) {
		return &ValidationError{}
	}
	return vd.detailedError(kind)
}

func (vd *validator) detailedError(kind ErrorKind) *ValidationError {
	return &ValidationError{
		SchemaURL:        vd.sch.Location,
		InstanceLocation: vd.instanceLocation(),
		ErrorKind:        kind,
		Causes:           nil,
	}
}

// A validation limit prevents a decision. Applicators must not invert it
// or copy the path into a wrapper at every level.
func (vd *validator) stopOnLimit(err error) bool {
	verr, _ := err.(*ValidationError)
	if verr == nil {
		return false
	}
	if _, depth := verr.ErrorKind.(*kind.DepthLimit); !depth && !verr.numericLimit() {
		return false
	}
	vd.limit = verr
	return true
}

// addErr records a validation failure and reports whether traversal must stop.
func (vd *validator) addErr(err error) bool {
	if err == nil {
		return false
	}
	if vd.stopOnLimit(err) {
		return vd.depthExceeded()
	}
	vd.errors = append(vd.errors, err.(*ValidationError))
	return false
}

// Property names and decoded content start separate validations. Check the
// cause before replacing their top-level schema wrapper with the keyword.
func (vd *validator) addNestedError(err error, location string, k ErrorKind) bool {
	verr := err.(*ValidationError)
	if len(verr.Causes) == 1 {
		if _, depth := verr.Causes[0].ErrorKind.(*kind.DepthLimit); depth {
			vd.limit = verr.Causes[0]
			return true
		}
	}
	verr.InstanceLocation = vd.instanceLocation()
	verr.SchemaURL = location
	verr.ErrorKind = k
	return vd.addErr(verr)
}

func (vd *validator) addError(kind ErrorKind) {
	vd.addErr(vd.error(kind))
}

func (vd *validator) addErrors(errors []*ValidationError, kind ErrorKind) {
	err := vd.error(kind)
	err.Causes = errors
	vd.errors = append(vd.errors, err)
}

func (vd *validator) findMissing(obj map[string]any, reqd []string) []string {
	var missing []string
	for _, pname := range reqd {
		if _, ok := obj[pname]; !ok {
			if vd.boolResult {
				return []string{} // non-nil
			}
			missing = append(missing, pname)
		}
	}
	return missing
}

// --

type scope struct {
	sch *Schema

	// if empty, compute from self.sch and self.parent.sch.
	// not empty, only when there is a jump i.e, $ref, $XXXRef
	refKeyword string

	// Number of instance tokens. Same-value checks keep the parent depth.
	depth int

	parent *scope
	next   *scope
}

// Validation visits siblings in order. Reuse the child at each depth once
// its previous validation has returned. Extensions start private branches.
func (sc *scope) child(sch *Schema, refKeyword string, depth int) *scope {
	if sc.next == nil {
		sc.next = &scope{parent: sc}
	}
	child := sc.next
	child.sch = sch
	child.refKeyword = refKeyword
	child.depth = depth
	return child
}

func (sc *scope) checkCycle() *scope {
	for p := sc.parent; p != nil && p.depth == sc.depth; p = p.parent {
		if p.sch == sc.sch {
			return p
		}
	}
	return nil
}

func (sc *scope) kwLoc() string {
	var loc string
	for ; sc.parent != nil; sc = sc.parent {
		if sc.refKeyword != "" {
			loc = fmt.Sprintf("/%s%s", escape(sc.refKeyword), loc)
		} else {
			// An extension may enter a separately compiled schema.
			if suffix, ok := strings.CutPrefix(sc.sch.Location, sc.parent.sch.Location); ok {
				loc = suffix + loc
			}
		}
	}
	return loc
}

// --

type uneval struct {
	props     map[string]struct{}
	items     map[int]struct{}
	uncertain map[string]*ValidationError
}

// emptyUneval is shared by every validator that tracks nothing. It is never written to.
var emptyUneval = &uneval{}

func unevalFrom(v any, sch *Schema, callerNeeds bool) *uneval {
	switch v := v.(type) {
	case map[string]any:
		if !sch.allPropsEvaluated && (callerNeeds || sch.UnevaluatedProperties != nil) {
			uneval := &uneval{props: make(map[string]struct{}, len(v))}
			for k := range v {
				uneval.props[k] = struct{}{}
			}
			return uneval
		}
	case []any:
		if !sch.allItemsEvaluated && (callerNeeds || sch.UnevaluatedItems != nil) && sch.numItemsEvaluated < len(v) {
			uneval := &uneval{items: map[int]struct{}{}}
			for i := sch.numItemsEvaluated; i < len(v); i++ {
				uneval.items[i] = struct{}{}
			}
			return uneval
		}
	}
	return emptyUneval
}

func (ue *uneval) markUncertain(token string, err *ValidationError) {
	if ue.uncertain == nil {
		ue.uncertain = make(map[string]*ValidationError)
	}
	ue.uncertain[token] = err
}

// A successful branch settles its evaluated tokens. When a numeric limit
// prevents a decision, keep those tokens for the unevaluated keywords.
func (ue *uneval) merge(other *uneval, pending *ValidationError) {
	for k := range ue.props {
		if _, ok := other.props[k]; !ok {
			if pending == nil {
				delete(ue.props, k)
			} else {
				ue.markUncertain(k, pending)
			}
		}
	}
	for i := range ue.items {
		if _, ok := other.items[i]; !ok {
			if pending == nil {
				delete(ue.items, i)
			} else {
				ue.markUncertain(strconv.Itoa(i), pending)
			}
		}
	}
	if other.uncertain != nil && !ue.isEmpty() {
		for token, err := range other.uncertain {
			if pending != nil {
				err = pending
			}
			ue.markUncertain(token, err)
		}
	}
}

func (ue *uneval) isEmpty() bool {
	return len(ue.props) == 0 && len(ue.items) == 0
}

// --

type ValidationError struct {
	// absolute, dereferenced schema location.
	SchemaURL string

	// location of the JSON value within the instance being validated.
	InstanceLocation []string

	// kind of error
	ErrorKind ErrorKind

	// holds nested errors
	Causes []*ValidationError
}

type ErrorKind interface {
	KeywordPath() []string
	LocalizedString(*message.Printer) string
}
