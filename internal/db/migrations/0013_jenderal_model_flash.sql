-- Model Cloud berganti nama: irham-model-flash → jenderal-model-flash.
-- Nama lama tetap diterima di jalur request (dipetakan ke nama baru), jadi
-- aplikasi lama, API key dan percakapan tersimpan tetap jalan.
UPDATE models SET alias = 'jenderal-model-flash' WHERE alias = 'irham-model-flash';
UPDATE plans SET models = replace(models, 'irham-model-flash', 'jenderal-model-flash') WHERE models LIKE '%irham-model-flash%';
UPDATE orders SET models = replace(models, 'irham-model-flash', 'jenderal-model-flash') WHERE models LIKE '%irham-model-flash%';
UPDATE passes SET models = replace(models, 'irham-model-flash', 'jenderal-model-flash') WHERE models LIKE '%irham-model-flash%';
UPDATE api_keys SET allowed_models = replace(allowed_models, 'irham-model-flash', 'jenderal-model-flash') WHERE allowed_models LIKE '%irham-model-flash%';
UPDATE conversations SET model = 'jenderal-model-flash' WHERE model = 'irham-model-flash';
