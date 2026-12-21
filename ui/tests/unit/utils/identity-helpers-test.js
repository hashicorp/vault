/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

import { attachAliasCapabilities } from 'vault/utils/identity-helpers';
import { PATH_MAP } from 'vault/utils/constants/capabilities';
import { module, test } from 'qunit';

module('Unit | Utility | identity-helpers | attachAliasCapabilities', function () {
  function stubCapabilities(allowed) {
    return {
      requested: [],
      pathFor(key, params) {
        return PATH_MAP[key](params || {});
      },
      async fetch(paths) {
        this.requested = paths;
        const result = {};
        paths.forEach((path) => {
          const ok = allowed.includes(path);
          result[path] = { canDelete: ok, canUpdate: ok };
        });
        return result;
      },
    };
  }

  test('it checks entity alias capabilities on the entity-alias path', async function (assert) {
    const capabilities = stubCapabilities(['identity/entity-alias/id/alias-1']);
    const aliases = await attachAliasCapabilities({
      aliases: [{ id: 'alias-1' }, { id: 'alias-2' }],
      identityType: 'entity',
      capabilities,
    });

    assert.deepEqual(
      capabilities.requested,
      ['identity/entity-alias/id/alias-1', 'identity/entity-alias/id/alias-2'],
      'requests capabilities for identity/entity-alias/id/<alias_id>'
    );
    assert.true(aliases[0].canDelete, 'alias with delete on the alias path can be deleted');
    assert.true(aliases[0].canEdit, 'alias with update on the alias path can be edited');
    assert.false(aliases[1].canDelete, 'alias without delete on the alias path cannot be deleted');
    assert.false(aliases[1].canEdit, 'alias without update on the alias path cannot be edited');
  });

  test('it checks group alias capabilities on the group-alias path', async function (assert) {
    const capabilities = stubCapabilities(['identity/group-alias/id/alias-1']);
    const alias = await attachAliasCapabilities({
      aliases: { id: 'alias-1' },
      identityType: 'group',
      capabilities,
    });

    assert.deepEqual(
      capabilities.requested,
      ['identity/group-alias/id/alias-1'],
      'requests capabilities for identity/group-alias/id/<alias_id>'
    );
    assert.true(alias.canDelete, 'group alias with delete on the alias path can be deleted');
    assert.true(alias.canEdit, 'group alias with update on the alias path can be edited');
  });

  test('it returns an empty list without fetching capabilities', async function (assert) {
    const capabilities = stubCapabilities([]);
    const aliases = await attachAliasCapabilities({ aliases: [], identityType: 'entity', capabilities });
    assert.deepEqual(aliases, []);
    assert.deepEqual(capabilities.requested, []);
  });
});
