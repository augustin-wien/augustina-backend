CREATE TABLE IF NOT EXISTS newsletter_subscriber (
    id SERIAL PRIMARY KEY,
    email VARCHAR NOT NULL UNIQUE,
    firstname VARCHAR NOT NULL DEFAULT '',
    lastname VARCHAR NOT NULL DEFAULT '',
    status VARCHAR NOT NULL DEFAULT 'pending',
    source VARCHAR NOT NULL DEFAULT '',
    token VARCHAR NOT NULL UNIQUE,
    requested_at TIMESTAMPTZ NOT NULL,
    confirmed_at TIMESTAMPTZ,
    unsubscribed_at TIMESTAMPTZ,
    free_issue_item_id INTEGER,
    free_issue_at TIMESTAMPTZ,
    synced_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS newslettersubscriber_status ON newsletter_subscriber (status);

-- Opt-ins from the checkout before the double opt-in are taken over as confirmed, without a
-- confirmation date
INSERT INTO newsletter_subscriber (email, firstname, lastname, status, source, token, requested_at, created_at, updated_at)
SELECT DISTINCT ON (lower(trim(email)))
    lower(trim(email)), firstname, lastname, 'confirmed', 'checkout',
    replace(gen_random_uuid()::text || gen_random_uuid()::text, '-', ''),
    COALESCE(newsletter_at, created_at, now()), now(), now()
FROM customer
WHERE newsletter AND trim(email) <> ''
ORDER BY lower(trim(email)), newsletter_at
ON CONFLICT (email) DO NOTHING;

ALTER TABLE customer
    DROP COLUMN IF EXISTS newsletter,
    DROP COLUMN IF EXISTS newsletter_at;

ALTER TABLE settings
    ADD COLUMN IF NOT EXISTS newsletterfreeissueenabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS newsletterformtitle TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newsletterformintro TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newsletterfreeissuetext TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newsletterconsenttext TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newslettersuccesstext TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newslettercustomcss TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS newsletterlogo VARCHAR NOT NULL DEFAULT '';

INSERT INTO mail_templates (name, subject, body, created_at, updated_at)
VALUES (
    'newsletterConfirmation',
    'Bitte bestätige deine Newsletter-Anmeldung',
    '<p>Hallo{{ "{{" }}if .FirstName{{ "}}" }} {{ "{{" }}.FirstName{{ "}}" }}{{ "{{" }}end{{ "}}" }}!</p>
<p>Vielen Dank f&uuml;r deine Anmeldung zu unserem Newsletter. Bitte best&auml;tige sie mit einem Klick auf diesen Link:</p>
<p><a href="{{ "{{" }}.ConfirmURL{{ "}}" }}">Anmeldung best&auml;tigen</a></p>
<p>Der Link ist 14 Tage g&uuml;ltig. Wenn du dich nicht angemeldet hast, kannst du diese Mail ignorieren &ndash; ohne Best&auml;tigung bekommst du keinen Newsletter.</p>
<p>Viele Gr&uuml;&szlig;e<br/>Dein <em>Augustin</em>-Team</p>',
    now(),
    now()
)
ON CONFLICT (name) DO NOTHING;

INSERT INTO mail_templates (name, subject, body, created_at, updated_at)
VALUES (
    'newsletterFreeIssue',
    'Deine Gratis-Ausgabe: {{ "{{" }}.IssueName{{ "}}" }}',
    '<p>Hallo{{ "{{" }}if .FirstName{{ "}}" }} {{ "{{" }}.FirstName{{ "}}" }}{{ "{{" }}end{{ "}}" }}!</p>
<p>Als Dankesch&ouml;n f&uuml;r deine Newsletter-Anmeldung schenken wir dir die aktuelle Online-Ausgabe: <strong>{{ "{{" }}.IssueName{{ "}}" }}</strong></p>
{{ "{{" }}if .ImageURL{{ "}}" }}<p><img src="{{ "{{" }}.ImageURL{{ "}}" }}" alt="{{ "{{" }}.IssueName{{ "}}" }}" style="max-width:100%;height:auto;"></p>{{ "{{" }}end{{ "}}" }}
<p><a href="{{ "{{" }}.URL{{ "}}" }}">Jetzt lesen</a></p>
<p>Viele Gr&uuml;&szlig;e<br/>Dein <em>Augustin</em>-Team</p>
<p style="font-size:small">Du willst keinen Newsletter mehr? <a href="{{ "{{" }}.UnsubscribeURL{{ "}}" }}">Hier abmelden</a></p>',
    now(),
    now()
)
ON CONFLICT (name) DO NOTHING;
