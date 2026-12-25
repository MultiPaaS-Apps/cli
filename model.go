package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// commandFunc builds one leaf command; run passes its own, so model commands share --json and reporting.
type commandFunc func(use, short string, do func(context.Context, *session) (any, func(io.Writer), error)) *cobra.Command

// option is one input a model command takes: its flag, the input field it sets, its help, its kind
// ("string", "bool", "int", "list", "values" for an enum's VALUE or VALUE=GRAPHQL_NAME entries, "null" for a switch that
// clears its field, "false" for one that sets it false, "level" for a share level that sends null for off, or
// "value-descriptions" for repeatable VALUE=TEXT entries that set the description of the value of that name in --values), and a flag it can't be given with.
type option struct {
	flag, field, usage, kind string
	excludes                 string
	required                 bool
}

// row is what a model change returns: an entity, a field or a constraint.
type row interface{ GetId() string }

// mutation runs one model mutation with the command's input and returns the row it changed.
type mutation func(ctx context.Context, client graphql.Client, input map[string]any) (row, error)

// modelCommands are model show and the entity, enum, field and constraint commands. Each change prints the
// row it changed and the API version the model is at after it.
func modelCommands(command commandFunc) []*cobra.Command {
	description := option{flag: "description", field: "description", usage: "Plain-language meaning (up to 1000 characters); '' clears it"}
	valueDescriptions := option{flag: "value-description", field: "values", kind: "value-descriptions", usage: "VALUE=TEXT, a value's plain-language meaning (up to 1000 characters; VALUE= clears it); repeatable, only with --values, and VALUE must be one of them"}
	entityID := option{flag: "id", field: "entityId", usage: "the entity's id (from model show)", required: true}
	enumID := option{flag: "id", field: "enumTypeId", usage: "the enum type's id (from model show)", required: true}
	enumValues := option{flag: "values", field: "values", kind: "values", usage: "the enum's values, comma-separated; VALUE=API_NAME sets a value's GraphQL name (a value containing = needs one, e.g. a=b=A_EQ_B)"}
	fieldID := option{flag: "id", field: "fieldId", usage: "the field's id (from model show)", required: true}
	fieldOptions := []option{
		{flag: "name", field: "name", usage: "the field's display name"},
		description,
		{flag: "api-name", field: "graphqlFieldName", usage: "its GraphQL field name (default: from the name)"},
		{flag: "required", field: "required", usage: "a record must have a value", kind: "bool"},
		{flag: "not-null", field: "notNull", usage: "the field always holds a value: a record without one gets the default, and existing records without one are given it (needs --default, or a default already set)", kind: "bool"},
		{flag: "default", field: "defaultValue", usage: "the value a record gets when it is written without one: a number for a number field, true or false for a boolean field, a record id for a reference field, else the text as given (an enum value, or an ISO timestamp for a timestamp field)"},
		{flag: "enum-type", field: "enumTypeId", usage: "an enum field's enum type id (from model show)"},
		{flag: "references", field: "referencesEntityId", usage: "a reference field's target entity id"},
		{flag: "related", field: "relatedFieldId", usage: "a related field's reference field id"},
		{flag: "parent", field: "isParent", usage: "a reference to the record's parent", kind: "bool"},
		{flag: "max-file-bytes", field: "maxFileBytes", usage: "a file field's maximum size in bytes (default: 512 MiB)", kind: "int"},
	}
	fieldType := option{flag: "type", field: "type", usage: "text, number, boolean, timestamp, enum (needs --enum-type), reference, related or file; --list makes a text or enum field hold a list"}
	return []*cobra.Command{
		group("model", "An application's model", modelShow(command)),
		group("entity", "Declare, change and delete entities",
			change(command, "create", "Declare an entity", "entity", createEntity,
				option{flag: "name", field: "name", usage: "the entity's name", required: true},
				option{flag: "type-name", field: "graphqlTypeName", usage: "its GraphQL type name (default: from the name), not one the generated API has for itself, such as Query, User or File"},
				option{flag: "plural-name", field: "graphqlPluralName", usage: "its GraphQL plural name (default: from the name)"},
				description),
			change(command, "update", "Rename an entity, set or change its description, change whether it is managed, or share its new records with the app-tenant", "entity", updateEntity,
				entityID,
				option{flag: "name", field: "name", usage: "the entity's new name"},
				option{flag: "type-name", field: "graphqlTypeName", usage: "its new GraphQL type name, not one the generated API has for itself, such as Query, User or File"},
				option{flag: "plural-name", field: "graphqlPluralName", usage: "its new GraphQL plural name"},
				description,
				option{flag: "managed", field: "managed", usage: "whether the entity is managed", kind: "bool"},
				option{flag: "share-with-tenant", field: "shareNewRecordsWithTenant", usage: "share each new record with everyone in its app-tenant: view, edit, or off to stop", kind: "level"}),
			change(command, "delete", "Delete an entity", "entity", deleteEntity, entityID),
			deprecatedAs(change(command, "retire", "Retire an entity", "entity", retireEntity, entityID), "entity retire", "entity delete"),
		),
		group("enum", "Declare, change and delete enum types",
			change(command, "create", "Declare an enum type", "enumType", createEnumType,
				option{flag: "name", field: "name", usage: "the enum's name", required: true},
				option{flag: "type-name", field: "graphqlTypeName", usage: "its GraphQL type name (default: from the name), not one the generated API has for itself, such as Query, User or File"},
				description,
				withRequired(enumValues),
				valueDescriptions),
			change(command, "update", "Rename an enum type, set or change its description, or replace its values (each with its own description)", "enumType", updateEnumType,
				enumID,
				option{flag: "name", field: "name", usage: "the enum's new name"},
				option{flag: "type-name", field: "graphqlTypeName", usage: "its new GraphQL type name, not one the generated API has for itself, such as Query, User or File"},
				description,
				withUsage(enumValues, enumValues.usage+". Replaces the whole list: a value left out is removed (refused while a record or a field default holds it), and a name not given goes back to its default"),
				withUsage(valueDescriptions, valueDescriptions.usage+". The list replaces the old one, so a value with no description here has none afterwards")),
			change(command, "delete", "Delete an enum type", "enumType", deleteEnumType, enumID),
			deprecatedAs(change(command, "retire", "Retire an enum type", "enumType", retireEnumType, enumID), "enum retire", "enum delete"),
		),
		group("field", "Declare, change and delete fields",
			change(command, "add", "Add a field to an entity", "field", createField, append([]option{
				{flag: "entity", field: "entityId", usage: "the entity's id (from model show)", required: true},
				{flag: fieldType.flag, field: fieldType.field, usage: fieldType.usage, required: true},
				{flag: "lifecycle", field: "isLifecycle", usage: "the entity's lifecycle field", kind: "bool"},
				{flag: "list", field: "list", usage: "hold a list of values; only with --type text or enum, and set only when the field is added", kind: "bool"},
			}, fieldOptions...)...),
			change(command, "update", "Change a field", "field", updateField, append([]option{fieldID, fieldType,
				{flag: "clear-default", field: "defaultValue", usage: "remove the field's default (refused while the field is not null)", kind: "null", excludes: "default"},
				{flag: "nullable", field: "notNull", usage: "the field may be empty again", kind: "false", excludes: "not-null"},
			}, fieldOptions...)...),
			change(command, "delete", "Delete a field", "field", deleteField, fieldID),
			deprecatedAs(change(command, "retire", "Retire a field", "field", retireField, fieldID), "field retire", "field delete"),
		),
		group("constraint", "Declare and delete unique constraints",
			change(command, "add", "Make a set of an entity's fields unique together", "constraint", createConstraint,
				option{flag: "entity", field: "entityId", usage: "the entity's id (from model show)", required: true},
				option{flag: "fields", field: "fieldIds", usage: "the field ids, comma-separated", kind: "list", required: true}),
			change(command, "delete", "Delete a constraint", "constraint", deleteConstraint,
				option{flag: "id", field: "constraintId", usage: "the constraint's id (from model show)", required: true}),
			deprecatedAs(change(command, "retire", "Retire a constraint", "constraint", retireConstraint,
				option{flag: "id", field: "constraintId", usage: "the constraint's id (from model show)", required: true}), "constraint retire", "constraint delete"),
		),
	}
}

func modelShow(command commandFunc) *cobra.Command {
	var appID string
	show := command("show", "Show an application's entities, fields, constraints and enum types", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		shown, err := s.model(ctx, appID)
		return shown, func(out io.Writer) { printModel(out, shown) }, err
	})
	appFlag(show, &appID)
	return show
}

// change is one model command: it sends its mutation with the flags given, in the app's scope.
func change(command commandFunc, use, short, noun string, mutate mutation, options ...option) *cobra.Command {
	var appID string
	var cmd *cobra.Command
	cmd = command(use, short, func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		input, err := readInput(cmd, options)
		if err != nil {
			return nil, nil, err
		}
		var changed row
		version, err := s.change(ctx, appID, func(client graphql.Client) (err error) {
			changed, err = mutate(ctx, client, input)
			return err
		})
		result := map[string]any{noun: changed, "apiVersion": version}
		return result, func(out io.Writer) {
			fmt.Fprintf(out, "%s %s\n", noun, changed.GetId())
			if version == "" {
				fmt.Fprintln(out, "Changed; its API version could not be read. Run model show for the current version.")
				return
			}
			fmt.Fprintf(out, "API version %s\n", version)
		}, err
	})
	appFlag(cmd, &appID)
	for _, o := range options {
		switch o.kind {
		case "bool", "null", "false":
			cmd.Flags().Bool(o.flag, false, o.usage)
		case "int":
			cmd.Flags().Int64(o.flag, 0, o.usage)
		case "list", "values":
			cmd.Flags().StringSlice(o.flag, nil, o.usage)
		case "value-descriptions":
			cmd.Flags().StringArray(o.flag, nil, o.usage)
		default:
			cmd.Flags().String(o.flag, "", o.usage)
		}
		if o.required {
			_ = cmd.MarkFlagRequired(o.flag)
		}
	}
	for _, o := range options {
		if o.excludes != "" {
			cmd.MarkFlagsMutuallyExclusive(o.flag, o.excludes)
		}
	}
	return cmd
}

// readInput is the mutation input from the flags given on the command line, so an update changes only what was named.
// A "null" or "false" flag sends null or false for its input field, and nothing when given =false.
// A "value-descriptions" flag sets the description of the enum values named in --values, and is refused without them.
func readInput(cmd *cobra.Command, options []option) (map[string]any, error) {
	input := map[string]any{}
	for _, o := range options {
		if !cmd.Flags().Changed(o.flag) {
			continue
		}
		switch o.kind {
		case "value-descriptions":
			entries, _ := cmd.Flags().GetStringArray(o.flag)
			values, ok := input["values"].([]map[string]any)
			if !ok {
				return nil, fmt.Errorf("--%s needs --values, which replaces the whole list of values", o.flag)
			}
			if err := describeValues(values, entries, o.flag); err != nil {
				return nil, err
			}
		case "bool":
			input[o.field], _ = cmd.Flags().GetBool(o.flag)
		case "int":
			input[o.field], _ = cmd.Flags().GetInt64(o.flag)
		case "list":
			input[o.field], _ = cmd.Flags().GetStringSlice(o.flag)
		case "values":
			entries, _ := cmd.Flags().GetStringSlice(o.flag)
			input[o.field] = enumValueInputs(entries)
		case "null":
			if on, _ := cmd.Flags().GetBool(o.flag); on {
				input[o.field] = nil
			}
		case "false":
			if on, _ := cmd.Flags().GetBool(o.flag); on {
				input[o.field] = false
			}
		case "level":
			level, _ := cmd.Flags().GetString(o.flag)
			if level == "off" {
				input[o.field] = nil
			} else {
				input[o.field] = level
			}
		default:
			input[o.field], _ = cmd.Flags().GetString(o.flag)
		}
	}
	return input, nil
}

// describeValues sets each entry's description on the value it names. An entry is VALUE, then "=", then the text;
// whitespace before VALUE and between VALUE and "=" is ignored. When several values' names fit, the longest wins, so
// a value name may itself contain "=".
func describeValues(values []map[string]any, entries []string, flag string) error {
	for _, entry := range entries {
		if !strings.Contains(entry, "=") {
			return fmt.Errorf("--%s %q is not VALUE=TEXT", flag, entry)
		}
		entry = strings.TrimLeftFunc(entry, unicode.IsSpace)
		matched, text := -1, ""
		for i, v := range values {
			name, _ := v["value"].(string)
			rest, found := strings.CutPrefix(entry, name)
			if rest = strings.TrimLeftFunc(rest, unicode.IsSpace); !found || !strings.HasPrefix(rest, "=") {
				continue
			}
			if matched < 0 || len(name) > len(values[matched]["value"].(string)) {
				matched, text = i, rest[1:]
			}
		}
		if matched < 0 {
			name, _, _ := strings.Cut(entry, "=")
			return fmt.Errorf("--%s names %q, which is not one of --values", flag, strings.TrimSpace(name))
		}
		values[matched]["description"] = text
	}
	return nil
}

// enumValueInputs turns VALUE or VALUE=GRAPHQL_NAME entries into EnumValueInput objects, splitting on the last "="
// and trimming spaces around each part.
func enumValueInputs(entries []string) []map[string]any {
	values := []map[string]any{}
	for _, entry := range entries {
		value, name := entry, ""
		named := false
		if i := strings.LastIndex(entry, "="); i >= 0 {
			value, name, named = entry[:i], entry[i+1:], true
		}
		input := map[string]any{"value": strings.TrimSpace(value)}
		if named {
			input["graphqlName"] = strings.TrimSpace(name)
		}
		values = append(values, input)
	}
	return values
}

func withRequired(o option) option {
	o.required = true
	return o
}

func withUsage(o option, usage string) option {
	o.usage = usage
	return o
}

func createEntity(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	created, err := CreateEntity(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &created.CreateEntity.EntityParts, nil
}

func updateEntity(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	updated, err := UpdateEntity(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &updated.UpdateEntity.EntityParts, nil
}

func deleteEntity(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	deleted, err := DeleteEntity(ctx, client, input["entityId"].(string))
	if err != nil {
		return nil, err
	}
	return &deleted.DeleteEntity.EntityParts, nil
}

func retireEntity(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	retired, err := RetireEntity(ctx, client, input["entityId"].(string))
	if err != nil {
		return nil, err
	}
	return &retired.RetireEntity.EntityParts, nil
}

func createEnumType(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	created, err := CreateEnumType(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &created.CreateEnumType.EnumTypeParts, nil
}

func updateEnumType(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	updated, err := UpdateEnumType(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &updated.UpdateEnumType.EnumTypeParts, nil
}

func deleteEnumType(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	deleted, err := DeleteEnumType(ctx, client, input["enumTypeId"].(string))
	if err != nil {
		return nil, err
	}
	return &deleted.DeleteEnumType.EnumTypeParts, nil
}

func retireEnumType(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	retired, err := RetireEnumType(ctx, client, input["enumTypeId"].(string))
	if err != nil {
		return nil, err
	}
	return &retired.RetireEnumType.EnumTypeParts, nil
}

func createField(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	if given, ok := input["defaultValue"].(string); ok {
		value, err := fieldDefault(input["type"].(string), given, input["list"] == true)
		if err != nil {
			return nil, err
		}
		input["defaultValue"] = value
	}
	created, err := CreateField(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &created.CreateField.FieldParts, nil
}

func updateField(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	if given, ok := input["defaultValue"].(string); ok {
		fieldType, list, err := updatedFieldShape(ctx, client, input)
		if err != nil {
			return nil, err
		}
		value, err := fieldDefault(fieldType, given, list)
		if err != nil {
			return nil, err
		}
		input["defaultValue"] = value
	}
	updated, err := UpdateField(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &updated.UpdateField.FieldParts, nil
}

// updatedFieldShape is the type a --default must fit, the --type given or else the field's own, and whether the
// field holds a list, which never changes.
func updatedFieldShape(ctx context.Context, client graphql.Client, input map[string]any) (string, bool, error) {
	fieldID := input["fieldId"].(string)
	current, err := Field(ctx, client, fieldID)
	if err != nil {
		return "", false, err
	}
	if current.Field == nil {
		return "", false, &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "no field " + fieldID + " in this application"}
	}
	if fieldType, ok := input["type"].(string); ok {
		return fieldType, current.Field.List, nil
	}
	return current.Field.Type, current.Field.List, nil
}

func deleteField(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	deleted, err := DeleteField(ctx, client, input["fieldId"].(string))
	if err != nil {
		return nil, err
	}
	return &deleted.DeleteField.FieldParts, nil
}

func retireField(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	retired, err := RetireField(ctx, client, input["fieldId"].(string))
	if err != nil {
		return nil, err
	}
	return &retired.RetireField.FieldParts, nil
}

// fieldDefault is a --default value as the JSON value a field of fieldType stores. The platform refuses a default on
// a file or related field, so the CLI refuses it without sending the change.
func fieldDefault(fieldType, given string, list bool) (any, error) {
	if list {
		var elements []*string
		refused := fmt.Errorf(`--default for a list field must be a JSON array of strings, such as '["a","b"]', not %q`, given)
		if err := json.Unmarshal([]byte(given), &elements); err != nil || elements == nil {
			return nil, refused
		}
		values := make([]string, len(elements))
		for i, element := range elements {
			if element == nil {
				return nil, refused
			}
			values[i] = *element
		}
		return values, nil
	}
	switch fieldType {
	case "number":
		number, err := strconv.ParseFloat(given, 64)
		if err != nil || math.IsInf(number, 0) || math.IsNaN(number) {
			return nil, fmt.Errorf("--default for a number field must be a number, not %q", given)
		}
		return number, nil
	case "boolean":
		switch given {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, fmt.Errorf("--default for a boolean field must be true or false, not %q", given)
	case "file", "related":
		return nil, fmt.Errorf("a %s field can't have a default", fieldType)
	default:
		return given, nil
	}
}

func createConstraint(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	created, err := CreateConstraint(ctx, client, input)
	if err != nil {
		return nil, err
	}
	return &created.CreateConstraint.ConstraintParts, nil
}

func deleteConstraint(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	deleted, err := DeleteConstraint(ctx, client, input["constraintId"].(string))
	if err != nil {
		return nil, err
	}
	return &deleted.DeleteConstraint.ConstraintParts, nil
}

func retireConstraint(ctx context.Context, client graphql.Client, input map[string]any) (row, error) {
	retired, err := RetireConstraint(ctx, client, input["constraintId"].(string))
	if err != nil {
		return nil, err
	}
	return &retired.RetireConstraint.ConstraintParts, nil
}

// shownModel is model show's answer: the API version the model is at ("" before the first change), its entities
// and its enum types.
type shownModel struct {
	APIVersion string          `json:"apiVersion"`
	Entities   []shownEntity   `json:"entities"`
	Enums      []EnumTypeParts `json:"enums"`
}

type shownEntity struct {
	EntityParts
	Fields      []FieldParts      `json:"fields"`
	Constraints []ConstraintParts `json:"constraints"`
}

// model reads appID's model. The version is read first, so the model shown is at least that version.
func (s *session) model(ctx context.Context, appID string) (shownModel, error) {
	scope, err := s.appScope(ctx, appID, "")
	if err != nil {
		return shownModel{}, err
	}
	version, err := s.latestVersion(ctx, scope)
	if err != nil {
		return shownModel{}, err
	}
	entities, err := pages(func(page PageInput) ([]EntityParts, bool, error) {
		var listed *EntitiesResponse
		err := s.call(ctx, scope, func(client graphql.Client) (err error) {
			listed, err = Entities(ctx, client, page)
			return err
		})
		if err != nil {
			return nil, false, err
		}
		items := []EntityParts{}
		for _, item := range listed.Entities.Items {
			items = append(items, item.EntityParts)
		}
		return items, listed.Entities.PageInfo.HasMore, nil
	})
	if err != nil {
		return shownModel{}, err
	}
	enums, err := pages(func(page PageInput) ([]EnumTypeParts, bool, error) {
		var listed *EnumTypesResponse
		err := s.call(ctx, scope, func(client graphql.Client) (err error) {
			listed, err = EnumTypes(ctx, client, page)
			return err
		})
		if err != nil {
			return nil, false, err
		}
		items := []EnumTypeParts{}
		for _, item := range listed.EnumTypes.Items {
			items = append(items, item.EnumTypeParts)
		}
		return items, listed.EnumTypes.PageInfo.HasMore, nil
	})
	if err != nil {
		return shownModel{}, err
	}
	shown := shownModel{APIVersion: version, Entities: []shownEntity{}, Enums: enums}
	for _, entity := range entities {
		fields, err := pages(func(page PageInput) ([]FieldParts, bool, error) {
			var listed *FieldsResponse
			err := s.call(ctx, scope, func(client graphql.Client) (err error) {
				listed, err = Fields(ctx, client, entity.Id, page)
				return err
			})
			if err != nil {
				return nil, false, err
			}
			items := []FieldParts{}
			for _, item := range listed.Fields.Items {
				items = append(items, item.FieldParts)
			}
			return items, listed.Fields.PageInfo.HasMore, nil
		})
		if err != nil {
			return shownModel{}, err
		}
		constraints, err := pages(func(page PageInput) ([]ConstraintParts, bool, error) {
			var listed *ConstraintsResponse
			err := s.call(ctx, scope, func(client graphql.Client) (err error) {
				listed, err = Constraints(ctx, client, entity.Id, page)
				return err
			})
			if err != nil {
				return nil, false, err
			}
			items := []ConstraintParts{}
			for _, item := range listed.Constraints.Items {
				items = append(items, item.ConstraintParts)
			}
			return items, listed.Constraints.PageInfo.HasMore, nil
		})
		if err != nil {
			return shownModel{}, err
		}
		shown.Entities = append(shown.Entities, shownEntity{EntityParts: entity, Fields: fields, Constraints: constraints})
	}
	return shown, nil
}

// change runs one model mutation in appID's scope, then reads the API version the model is at after it.
// The version is "" when the change committed but its version couldn't be read.
// ponytail: the newest revision, not the one this write minted; someone else's change in between is reported instead.
// The exact id needs the mutations to return it.
func (s *session) change(ctx context.Context, appID string, mutate func(graphql.Client) error) (string, error) {
	scope, err := s.appScope(ctx, appID, "")
	if err != nil {
		return "", err
	}
	if err := s.call(ctx, scope, mutate); err != nil {
		return "", err
	}
	version, err := s.latestVersion(ctx, scope)
	if err != nil {
		return "", nil
	}
	return version, nil
}

// latestVersion is the id of the model's newest revision, or "" when it has none.
func (s *session) latestVersion(ctx context.Context, scope string) (string, error) {
	var latest *LatestModelRevisionResponse
	err := s.call(ctx, scope, func(client graphql.Client) (err error) {
		latest, err = LatestModelRevision(ctx, client)
		return err
	})
	if err != nil || len(latest.ModelRevisions.Items) == 0 {
		return "", err
	}
	return latest.ModelRevisions.Items[0].Id, nil
}

// appScope is the scope sent for appID, or for its app-tenant tenantID when that is not "": the first
// entitlement that reaches it. An app-tenant-level entitlement reaches only its own app-tenant; one above it
// reaches an app-tenant the server lets it enter.
func (s *session) appScope(ctx context.Context, appID, tenantID string) (string, error) {
	deployer, err := s.deployer()
	if err != nil {
		return "", err
	}
	if deployer {
		return deployerScope(appID, tenantID), nil
	}
	entitlements, err := s.entitlements(ctx)
	if err != nil {
		return "", err
	}
	for _, entitlement := range entitlements {
		if entitlement.AppTenantId != "" {
			if entitlement.ApplicationId == appID && (tenantID == "" || tenantID == entitlement.AppTenantId) {
				return entitlement.Client.Id + "/" + appID + "/" + entitlement.AppTenantId, nil
			}
			continue
		}
		apps, err := s.appsIn(ctx, entitlement)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(apps, func(candidate app) bool { return candidate.ID == appID }) {
			continue
		}
		scope := entitlement.Client.Id + "/" + appID
		if tenantID == "" {
			return scope, nil
		}
		scope += "/" + tenantID
		entered, err := s.entersScope(ctx, scope)
		if err != nil {
			return "", err
		}
		if entered {
			return scope, nil
		}
	}
	if tenantID != "" {
		return "", &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "no app-tenant " + tenantID + " of application " + appID + " that you can reach"}
	}
	return "", &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "no application " + appID + " that you can reach"}
}

// entersScope is whether the server lets the caller act in scope, asked with a query no permission gates. The server
// checks entry before any resolver runs and refuses what the caller can't enter, an unknown, deleted or
// other-application's app-tenant and one in a removed environment included, with UNAUTHORIZED. call has already
// refreshed the token once by then, so that UNAUTHORIZED is the entry refusal. Any other error is passed on.
func (s *session) entersScope(ctx context.Context, scope string) (bool, error) {
	err := s.call(ctx, scope, func(client graphql.Client) error {
		_, err := Me(ctx, client)
		return err
	})
	if err != nil && asCLIError(err).Code == "UNAUTHORIZED" {
		return false, nil
	}
	return err == nil, err
}

// envScope is the scope sent for an environment: the server resolves it to the environment's application.
func envScope(envID string) string { return "env:" + envID }

// scopeIn is envID's scope when it is not "", else appID's, which acts in the default environment.
// An envID that is not one of appID's environments is refused, because --app can come from multipaas.json.
func (s *session) scopeIn(ctx context.Context, appID, envID string) (string, error) {
	scope, err := s.appScope(ctx, appID, "")
	if err != nil || envID == "" {
		return scope, err
	}
	owned, err := s.environmentsIn(ctx, scope)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(owned, func(e EnvironmentParts) bool { return e.Id == envID }) {
		return "", &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "environment " + envID + " is not an environment of application " + appID + ": check --env against envs list --app " + appID}
	}
	return envScope(envID), nil
}

// envFlag is --env. An --env given empty is refused, never read as the default environment.
func envFlag(cmd *cobra.Command, envID *string) {
	cmd.Flags().StringVar(envID, "env", "", "the environment's id (from envs list; default: the application's default environment)")
	previous := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if previous != nil {
			if err := previous(cmd, args); err != nil {
				return err
			}
		}
		if cmd.Flags().Changed("env") && *envID == "" {
			return fmt.Errorf("--env is empty: give an environment id from envs list, or leave --env off for its default")
		}
		return nil
	}
}

// projectEnvDefault is the default an --env from envFlagFromProject takes, as its help names it.
const projectEnvDefault = "default: multipaas.json's environmentId for the same application, else the application's default environment"

// envFlagFromProject is --env, which defaults to multipaas.json's environmentId when that file is for appID.
// A non-nil skip that returns true leaves --env unset without a default.
func envFlagFromProject(cmd *cobra.Command, appID, envID *string, skip func() bool) {
	envFlag(cmd, envID)
	cmd.Flags().Lookup("env").Usage = "the environment's id (from envs list; " + projectEnvDefault + ")"
	previous := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if err := previous(cmd, args); err != nil {
			return err
		}
		if *envID != "" || (skip != nil && skip()) {
			return nil
		}
		config, err := readProject()
		if err != nil {
			return err
		}
		if config.ApplicationID == *appID {
			*envID = config.EnvironmentID
		}
		return nil
	}
}

// tenantsEnvFlag is --env for a command that lists app-tenants, which without it also lists those the developer holds a role in directly.
func tenantsEnvFlag(cmd *cobra.Command, envID *string) {
	envFlag(cmd, envID)
	cmd.Flags().Lookup("env").Usage = "the environment's id (from envs list); with it, only that environment's app-tenants. Without it: the default environment's, plus any app-tenant you hold a role at directly, whatever environment it is in"
}

// inApp runs one operation in appID's scope.
func (s *session) inApp(ctx context.Context, appID string, operation func(graphql.Client) error) error {
	scope, err := s.appScope(ctx, appID, "")
	if err != nil {
		return err
	}
	return s.call(ctx, scope, operation)
}

// inEnv runs one operation in envID's scope, or in appID's when envID is "".
func (s *session) inEnv(ctx context.Context, appID, envID string, operation func(graphql.Client) error) error {
	scope, err := s.scopeIn(ctx, appID, envID)
	if err != nil {
		return err
	}
	return s.call(ctx, scope, operation)
}

func printModel(out io.Writer, shown shownModel) {
	fmt.Fprintf(out, "API version %s\n", shown.APIVersion)
	for _, entity := range shown.Entities {
		fmt.Fprintf(out, "\n%s (%s, managed %t%s)  %s\n", entity.Name, entity.GraphqlTypeName, entity.Managed, sharesNewRecords(entity.ShareNewRecordsWithTenant), entity.Id)
		if entity.Description != nil {
			fmt.Fprintf(out, "  %s\n", oneLine(*entity.Description, math.MaxInt))
		}
		table(out, "  FIELD\tTYPE\tREQUIRED\tNOT NULL\tDEFAULT\tID\tDESCRIPTION", entity.Fields, func(f FieldParts) string {
			kind := f.Type
			if f.List {
				kind = "list-of-" + kind
			}
			if f.EnumType != nil {
				kind += " " + f.EnumType.Name
			}
			if f.MaxFileBytes != nil {
				kind += fmt.Sprintf(" (max %d bytes)", int64(*f.MaxFileBytes))
			}
			return "  " + f.GraphqlFieldName + "\t" + kind + "\t" + strconv.FormatBool(f.Required) + "\t" + strconv.FormatBool(f.NotNull) + "\t" + shownDefault(f.DefaultValue) + "\t" + f.Id + "\t" + shownDescription(f.Description, 60)
		})
		for _, constraint := range entity.Constraints {
			ids := []string{}
			for _, field := range constraint.Fields.Items {
				ids = append(ids, field.Id)
			}
			fmt.Fprintf(out, "  %s on %s  %s\n", constraint.Kind, strings.Join(ids, ", "), constraint.Id)
		}
	}
	printEnums(out, shown.Enums)
}

// sharesNewRecords is the listing's note of the level each new record is shared with the app-tenant at, if any.
func sharesNewRecords(level *RecordAccessLevel) string {
	if level == nil {
		return ""
	}
	return fmt.Sprintf(", shares new records: %s", *level)
}

// shownDefault is a field's default as JSON, so the text "3" and the number 3 print differently, or "-" when it has none.
func shownDefault(value *json.RawMessage) string {
	if value == nil {
		return "-"
	}
	return string(*value)
}

func printEnums(out io.Writer, enums []EnumTypeParts) {
	for _, enum := range enums {
		fmt.Fprintf(out, "\nenum %s (%s)  %s\n", enum.Name, enum.GraphqlTypeName, enum.Id)
		if enum.Description != nil {
			fmt.Fprintf(out, "  %s\n", oneLine(*enum.Description, math.MaxInt))
		}
		for _, value := range enum.Values {
			fmt.Fprintf(out, "  %s = %s%s\n", value.Value, value.GraphqlName, valueNote(value.Description))
		}
	}
}

func valueNote(description *string) string {
	if description == nil {
		return ""
	}
	return "  " + oneLine(*description, math.MaxInt)
}

// shownDescription is a description on one line, cut to max characters with an ellipsis, or "-" when there is none.
func shownDescription(description *string, max int) string {
	if description == nil {
		return "-"
	}
	return oneLine(*description, max)
}

// oneLine is prose on one line: its whitespace collapsed to single spaces, any other control character shown as
// its escape, and cut to max characters. A stored value takes escapeControls, which keeps its spacing.
func oneLine(text string, max int) string {
	text = escapeControls(strings.Join(strings.Fields(text), " "))
	if runes := []rune(text); len(runes) > max {
		return string(runes[:max-1]) + "…"
	}
	return text
}

// escapeControls is text with each control character, tabs and line breaks included, shown as its escape.
func escapeControls(text string) string {
	var shown strings.Builder
	for _, r := range text {
		if unicode.IsControl(r) {
			quoted := strconv.QuoteRune(r)
			shown.WriteString(quoted[1 : len(quoted)-1])
		} else {
			shown.WriteRune(r)
		}
	}
	return shown.String()
}

func group(use, short string, children ...*cobra.Command) *cobra.Command {
	parent := &cobra.Command{Use: use, Short: short}
	parent.AddCommand(children...)
	return parent
}

// appFlag is --app, which defaults to multipaas.json's applicationId.
func appFlag(cmd *cobra.Command, appID *string) {
	cmd.Flags().StringVar(appID, "app", "", "the application's id (from apps list; default: multipaas.json's applicationId)")
	defaultFrom(cmd, appID, "app", nil, func(config projectConfig) string { return config.ApplicationID })
}
