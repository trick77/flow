-- The UI language and format locale were never read: the UI is English, formats are en-CH (ui/src/i18n/format.ts).
ALTER TABLE owner_profile DROP COLUMN language;
ALTER TABLE owner_profile DROP COLUMN format_locale;
