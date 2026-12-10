package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// NewsletterSubscriber holds the schema definition for a newsletter sign-up.
// A sign-up only counts once the address is confirmed through the link in the
// double opt-in mail.
type NewsletterSubscriber struct {
	ent.Schema
}

// Fields of the NewsletterSubscriber.
func (NewsletterSubscriber) Fields() []ent.Field {
	return []ent.Field{
		field.Int("id").
			Positive(),
		// Stored in lower case
		field.String("email").
			NotEmpty().
			Unique(),
		field.String("firstname").
			Default(""),
		field.String("lastname").
			Default(""),
		// pending, confirmed or unsubscribed
		field.String("status").
			Default("pending"),
		// Where the sign-up came from: checkout, form or backoffice
		field.String("source").
			Default(""),
		// Secret of the confirmation and unsubscribe links
		field.String("token").
			NotEmpty().
			Unique(),
		field.Time("requested_at"),
		field.Time("confirmed_at").
			Optional().
			Nillable(),
		field.Time("unsubscribed_at").
			Optional().
			Nillable(),
		// When the backoffice marked the current status as taken over into another tool, e.g.
		// the mailing software; a confirmation or unsubscription clears it
		field.Time("synced_at").
			Optional().
			Nillable(),
		// The online issue the subscriber got for free, and when
		field.Int("free_issue_item_id").
			Optional().
			Nillable(),
		field.Time("free_issue_at").
			Optional().
			Nillable(),
		field.Time("created_at"),
		field.Time("updated_at"),
	}
}

// Indexes of the NewsletterSubscriber.
func (NewsletterSubscriber) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("status"),
	}
}

// Annotations of the NewsletterSubscriber.
func (NewsletterSubscriber) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "newsletter_subscriber"},
	}
}
