/**
 * Copyright IBM Corp. 2016, 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

import { click, currentRouteName, currentURL, fillIn, visit } from '@ember/test-helpers';
import { module, test } from 'qunit';
import { setupApplicationTest } from 'ember-qunit';
import page from 'vault/tests/pages/access/identity/index';
import { login } from 'vault/tests/helpers/auth/auth-helpers';
import { runCmd, tokenWithPolicyCmd } from 'vault/tests/helpers/commands';
import { GENERAL } from 'vault/tests/helpers/general-selectors';
import { v4 as uuidv4 } from 'uuid';
import { setupMirage } from 'ember-cli-mirage/test-support';
import { Response } from 'miragejs';
import sinon from 'sinon';

module('Acceptance | /access/identity/entities', function (hooks) {
  setupApplicationTest(hooks);
  setupMirage(hooks);

  hooks.beforeEach(function () {
    // HDS table/dropdown observers can emit a benign "ResizeObserver loop" error that QUnit fails on.
    this._originalResizeObserver = window.ResizeObserver;
    window.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
    return login();
  });

  hooks.afterEach(function () {
    window.ResizeObserver = this._originalResizeObserver;
  });

  test('it renders the entities page', async function (assert) {
    await page.visit({ item_type: 'entities' });
    assert.strictEqual(
      currentRouteName(),
      'vault.cluster.access.identity.entities.index',
      'navigates to the correct route'
    );
  });

  test('it paginates beyond 100 entities and restores pagination from the URL', async function (assert) {
    const entities = Array.from({ length: 125 }, (_, index) => ({
      id: `entity-${index + 1}`,
      name: `pagination-entity-${index + 1}`,
      aliases: [],
    }));
    this.server.get('/identity/entity/id', () => ({
      data: {
        keys: entities.map((entity) => entity.id),
        key_info: Object.fromEntries(entities.map((entity) => [entity.id, entity])),
      },
    }));

    await visit('/vault/access/identity/entities');
    assert.dom(GENERAL.paginationInfo).includesText('125', 'all entities are available to pagination');
    await click(GENERAL.nextPage);
    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities?page=2',
      'page is reflected in the URL'
    );
    assert.dom(GENERAL.button('entity pagination-entity-11')).exists('the second page displays its entities');

    await fillIn(GENERAL.paginationSizeSelector, '100');
    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities?pageSize=100',
      'changing page size resets to the first page'
    );
    await click(GENERAL.nextPage);
    const lastPageURL = '/vault/access/identity/entities?page=2&pageSize=100';
    assert.strictEqual(currentURL(), lastPageURL, 'page and page size are reflected in the URL');
    assert
      .dom(GENERAL.tableParentRow)
      .exists({ count: 25 }, 'the final page shows the remaining 25 entities');
    assert.dom(GENERAL.button('entity pagination-entity-101')).exists('entities beyond 100 are accessible');
    assert.dom(GENERAL.button('entity pagination-entity-125')).exists('the final entity is accessible');

    await visit('/vault/dashboard');
    await visit(lastPageURL);
    assert
      .dom(GENERAL.button('entity pagination-entity-101'))
      .exists('a direct URL restores the selected page');
    assert.dom(GENERAL.tableParentRow).exists({ count: 25 }, 'a direct URL restores the selected page size');
  });

  test('it renders the groups page', async function (assert) {
    await page.visit({ item_type: 'groups' });
    assert.strictEqual(
      currentRouteName(),
      'vault.cluster.access.identity.groups.index',
      'navigates to the correct route'
    );
  });

  test('it renders popup menu for entities', async function (assert) {
    const name = `entity-${uuidv4()}`;
    await runCmd(`vault write identity/entity name="${name}" policies="default"`);
    await visit('/vault/access/identity/entities');
    assert.strictEqual(currentURL(), '/vault/access/identity/entities', 'navigates to entities tab');

    await click(`${GENERAL.listItem(name)} ${GENERAL.menuTrigger}`);
    assert
      .dom('.hds-dropdown ul')
      .hasText('Edit entity Create alias Disable entity Delete entity', 'all actions render for entities');
    await click(`${GENERAL.listItem(name)} ${GENERAL.menuItem('delete')}`);
    await click(GENERAL.confirmButton);
  });

  test('it tracks when an entity is edited from the list', async function (assert) {
    this.server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    this.server.get('/identity/entity/id/test', () => ({ data: { id: 'test', name: 'foo' } }));

    await visit('/vault/access/identity/entities');
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('edit')}`);

    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities/edit/test?from=list',
      'the edit URL records that navigation started from the list'
    );
    assert.dom(GENERAL.submitButton).exists('the entity edit form is displayed');

    await visit('/vault/access/identity/entities/test/details');
    await click('[data-test-entity-edit-link]');

    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities/edit/test',
      'editing from the details page does not retain the list entry point'
    );
    assert.dom(GENERAL.submitButton).exists('the entity edit form is displayed');
  });

  test('canceling an entity edit returns to the list or details based on the entry point', async function (assert) {
    this.server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    this.server.get('/identity/entity/id/test', () => ({ data: { id: 'test', name: 'foo' } }));

    await visit('/vault/access/identity/entities');
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('edit')}`);
    await click('[data-test-cancel-link]');

    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities',
      'cancel returns to the entities list'
    );
    assert.dom(GENERAL.button('entity foo')).exists('the entity is visible in the list');

    await visit('/vault/access/identity/entities/test/details');
    await click('[data-test-entity-edit-link]');
    await click('[data-test-cancel-link]');

    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities/test/details',
      'cancel returns to entity details when editing from details'
    );
    assert.dom('[data-test-entity-edit-link]').exists('the entity details page is displayed');
  });

  test('canceling a directly opened entity edit defaults to details', async function (assert) {
    this.server.get('/identity/entity/id/test', () => ({ data: { id: 'test', name: 'foo' } }));

    await visit('/vault/access/identity/entities/edit/test');
    await click('[data-test-cancel-link]');

    assert.strictEqual(currentURL(), '/vault/access/identity/entities/test/details', 'cancel opens details');
    assert.dom('[data-test-entity-edit-link]').exists('the entity details page is displayed');

    await visit('/vault/access/identity/entities/edit/test?from=unknown');
    await click('[data-test-cancel-link]');

    assert.strictEqual(
      currentURL(),
      '/vault/access/identity/entities/test/details',
      'an unrecognized entry point also returns to details'
    );
  });

  test('it lists a deleted policy that is still attached to an entity', async function (assert) {
    const name = `entity-${uuidv4()}`;
    const policy = `policy-${uuidv4()}`;
    await runCmd([
      `write sys/policies/acl/${policy} policy=${btoa('path "secret/*" { capabilities = ["read"] }')}`,
      `write identity/entity name=${name} policies=${policy}`,
      `delete sys/policies/acl/${policy}`,
    ]);
    await visit('/vault/access/identity/entities');
    await click(GENERAL.button(`entity ${name}`));

    assert.dom(GENERAL.hdsTab('policies')).exists('renders the policies tab');
    assert.dom(GENERAL.table('policy-list')).includesText(policy, 'lists the deleted policy');
  });

  test('it hides delete and shows create alias based on the token policy', async function (assert) {
    const name = `entity-${uuidv4()}`;
    const policy = `
      path "identity/entity/id" {
        capabilities = ["list"]
      }
      path "identity/entity/id/*" {
        capabilities = ["read", "update"]
      }
      path "identity/entity-alias" {
        capabilities = ["create"]
      }
    `;
    const restrictedToken = await runCmd([
      `write identity/entity name=${name} policies=default`,
      `write sys/policies/acl/entities-no-delete policy=${btoa(policy)}`,
      'write -field=client_token auth/token/create policies=entities-no-delete',
    ]);

    await login(restrictedToken);
    await visit('/vault/access/identity/entities');
    await click(`${GENERAL.listItem(name)} ${GENERAL.menuTrigger}`);

    assert
      .dom(GENERAL.menuItem('create alias'))
      .exists('create alias shows because the token can create identity/entity-alias');
    assert
      .dom(GENERAL.menuItem('delete'))
      .doesNotExist('delete entity is hidden because the token has no delete capability');
  });

  test('it renders popup menu for external groups', async function (assert) {
    const name = `external-${uuidv4()}`;
    await runCmd(`vault write identity/group name="${name}" policies="default" type="external"`);
    await visit('/vault/access/identity/groups');
    assert.strictEqual(currentURL(), '/vault/access/identity/groups', 'navigates to the groups tab');

    await click(`[data-test-popup-menu-trigger="${name}"]`);
    assert
      .dom('.hds-dropdown ul')
      .hasText('View details Edit details Delete group', 'all actions render for external groups');
    await click(GENERAL.menuItem('delete-group'));
    await click(GENERAL.confirmButton);
  });

  test('it renders popup menu for external groups with alias', async function (assert) {
    const groupId = '44b2f1d1-699a-4a79-3a7b-37e53e17e7b2';
    const groupName = 'external-hasalias';
    // only relevant response keys are stubbed to simplify testing (more data is actually returned by both endpoints)
    this.server.get('/identity/group/id', () => {
      return {
        data: {
          key_info: { [groupId]: { name: groupName } },
          keys: [groupId],
        },
      };
    });

    this.server.get(`/identity/group/id/${groupId}`, () => {
      return {
        data: {
          alias: { id: '15bac764-d690-b72a-9cbc-b1fdeac1af9e', name: 'alias-test' },
          type: 'external',
        },
      };
    });

    await visit('/vault/access/identity/groups');
    await click(`[data-test-popup-menu-trigger="${groupName}"]`);

    assert
      .dom('.hds-dropdown ul')
      .hasText('View details Edit details Delete group', 'all actions render for external groups with alias');
  });

  test('it renders popup menu for internal groups', async function (assert) {
    const name = `internal-${uuidv4()}`;
    await runCmd(`vault write identity/group name="${name}" policies="default" type="internal"`);
    await visit('/vault/access/identity/groups');
    await click(`[data-test-popup-menu-trigger="${name}"]`);
    assert
      .dom('.hds-dropdown ul')
      .hasText('View details Edit details Delete group', 'all actions render for internal groups');
    await click(GENERAL.menuItem('delete-group'));
    await click(GENERAL.confirmButton);
  });

  test('it should render correct flash message on entity delete failure', async function (assert) {
    server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    server.get('/identity/entity/id/test', () => ({ data: { name: 'foo' } }));

    const error = 'The entity could not be deleted';
    server.delete('/identity/entity/id/test', () => new Response(500, {}, { errors: [error] }));

    const flashSpy = sinon.spy(this.owner.lookup('service:flashMessages'), 'danger');

    await page.visit({ item_type: 'entities' });
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('delete')}`);
    await click(GENERAL.confirmButton);

    const message = `Error deleting entity foo: ${error}`;
    assert.true(flashSpy.calledWith(message), 'Correct flash message is shown');
  });

  test('it sends the disabled field when disabling an entity from the edit form', async function (assert) {
    server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    server.get('/identity/entity/id/test', () => ({ data: { name: 'foo', disabled: false } }));

    let requestBody;
    server.post('/identity/entity/id/test', (schema, request) => {
      requestBody = JSON.parse(request.requestBody);
      return new Response(200, {}, {});
    });

    await page.visit({ item_type: 'entities' });
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('edit')}`);
    await click(GENERAL.inputByAttr('disabled'));
    await click(GENERAL.submitButton);

    assert.true(requestBody.disabled, 'the disabled field is sent to the API when saving the entity');
  });

  test('it should render correct flash message on entity edit success', async function (assert) {
    server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    server.get('/identity/entity/id/test', () => ({ data: { name: 'foo' } }));

    server.post('/identity/entity/id/test', () => new Response(200, {}, {}));

    const flashSpy = sinon.spy(this.owner.lookup('service:flashMessages'), 'success');

    await page.visit({ item_type: 'entities' });
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('edit')}`);
    await click(GENERAL.submitButton);
    const message = `Successfully saved Entity: foo.`;
    assert.true(flashSpy.calledWith(message), 'Correct flash message is shown');
  });

  test('it should render correct flash message on entity edit failure', async function (assert) {
    server.get('/identity/entity/id', () => ({
      data: {
        key_info: { test: { name: 'foo' } },
        keys: ['test'],
      },
    }));
    server.get('/identity/entity/id/test', () => ({ data: { name: 'foo' } }));

    const error = 'The entity could not be edited';
    server.post('/identity/entity/id/test', () => new Response(500, {}, { errors: [error] }));

    await page.visit({ item_type: 'entities' });
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuTrigger}`);
    await click(`${GENERAL.listItem('foo')} ${GENERAL.menuItem('edit')}`);
    await click(GENERAL.submitButton);

    assert.dom(GENERAL.messageError).exists();
    assert.dom(GENERAL.messageDescription).hasText(error, 'Specific error message is rendered');
  });
});

// Read-only tokens must not see create, merge, or edit actions for entities and entity aliases.
module('Acceptance | Identity entities | read-only token', function (hooks) {
  setupApplicationTest(hooks);

  hooks.beforeEach(async function () {
    await login();
    this.entityId = await runCmd('write -field=id identity/entity name=read-only-entity');
    const accessor = await runCmd('read -field=accessor sys/auth/token');
    this.aliasId = await runCmd(
      `write -field=id identity/entity-alias name=read-only-alias mount_accessor=${accessor} canonical_id=${this.entityId}`
    );
    const policy = `
      path "identity/*" { capabilities = ["read", "list"] }
            path "sys/config/ui/checklist-state" { capabilities = ["read"] }
    `;
    const token = await runCmd(tokenWithPolicyCmd('entities-read-only', policy));
    await login(token);
  });

  hooks.afterEach(async function () {
    await login();
    await runCmd(`delete identity/entity-alias/id/${this.aliasId}`);
    await runCmd('delete identity/entity/name/read-only-entity');
  });

  test('it hides the merge and create actions on the entities list view', async function (assert) {
    await visit('/vault/access/identity/entities');
    assert.dom(GENERAL.hdsPageHeaderTitle).hasText('Entities', 'list view renders');
    assert.dom(GENERAL.button('entity read-only-entity')).exists('entity is listed');
    assert.dom(GENERAL.button('entity-merge-link')).doesNotExist('merge action is hidden');
    assert.dom(GENERAL.button('entity-create-link')).doesNotExist('create action is hidden');
  });

  test('it hides the edit and add alias actions on the entity details view', async function (assert) {
    await visit(`/vault/access/identity/entities/${this.entityId}/details`);
    assert.dom(GENERAL.hdsPageHeaderTitle).hasText('read-only-entity', 'details view renders');
    assert.dom('[data-test-entity-edit-link]').doesNotExist('edit action is hidden');
    assert.dom('[data-test-entity-create-link]').doesNotExist('add alias action is hidden');
  });

  test('it hides the edit action on the alias details view', async function (assert) {
    await visit(`/vault/access/identity/entities/aliases/${this.aliasId}/details`);
    assert.dom(GENERAL.hdsPageHeaderTitle).hasText('read-only-alias', 'details view renders');
    assert.dom('[data-test-alias-edit-link]').doesNotExist('edit action is hidden');
  });
});

// Capability gating must not hide entity actions from a user who is allowed to use them.
module('Acceptance | Identity entities | root token', function (hooks) {
  setupApplicationTest(hooks);

  hooks.beforeEach(async function () {
    await login();
    this.entityId = await runCmd('write -field=id identity/entity name=root-entity');
    const accessor = await runCmd('read -field=accessor sys/auth/token');
    this.aliasId = await runCmd(
      `write -field=id identity/entity-alias name=root-alias mount_accessor=${accessor} canonical_id=${this.entityId}`
    );
  });

  hooks.afterEach(async function () {
    await runCmd(`delete identity/entity-alias/id/${this.aliasId}`);
    await runCmd('delete identity/entity/name/root-entity');
  });

  test('it shows the edit and add alias actions on the entity details view', async function (assert) {
    await visit(`/vault/access/identity/entities/${this.entityId}/details`);
    assert.dom('[data-test-entity-edit-link]').exists('edit action is shown');
    assert.dom('[data-test-entity-create-link]').exists('add alias action is shown');
  });

  test('it shows the edit action on the alias details view', async function (assert) {
    await visit(`/vault/access/identity/entities/aliases/${this.aliasId}/details`);
    assert.dom('[data-test-alias-edit-link]').exists('edit action is shown');
  });
});
