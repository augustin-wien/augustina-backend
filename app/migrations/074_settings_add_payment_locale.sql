ALTER TABLE settings
    ADD COLUMN IF NOT EXISTS paymentcountrycode VARCHAR NOT NULL DEFAULT 'AT',
    ADD COLUMN IF NOT EXISTS paymentlanguage VARCHAR NOT NULL DEFAULT 'de-AT';

---- create above / drop below ----

ALTER TABLE settings
    DROP COLUMN IF EXISTS paymentcountrycode,
    DROP COLUMN IF EXISTS paymentlanguage;
