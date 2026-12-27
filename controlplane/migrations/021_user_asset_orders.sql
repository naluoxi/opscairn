CREATE TABLE user_asset_orders (
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('hosts', 'databases')),
    asset_ids bigint[] NOT NULL,
    PRIMARY KEY (user_id, kind)
);
