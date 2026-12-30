/**
 * Copyright IBM Corp. 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupTest } from 'ember-qunit';
import sinon from 'sinon';
import { getErrorResponse } from 'vault/tests/helpers/api/error-response';

module('Unit | Route | vault/cluster/secrets/backend overview', function (hooks) {
  setupTest(hooks);

  hooks.beforeEach(function () {
    this.route = this.owner.lookup('route:vault.cluster.secrets.backend.overview');
    const api = this.owner.lookup('service:api');
    this.staticListStub = sinon.stub(api.secrets, 'databaseListStaticRoles').resolves({ keys: [] });
    this.dynamicListStub = sinon.stub(api.secrets, 'databaseListRoles').resolves({ keys: [] });
    this.getRoleOptions = async () => this.route.getRoleOptions(await this.route.listRoles('database'));
  });

  module('getRoleOptions', function () {
    test('it lists static and dynamic roles together', async function (assert) {
      this.staticListStub.resolves({ keys: ['10-static', '8-static'] });
      this.dynamicListStub.resolves({ keys: ['10', '8'] });

      const options = await this.getRoleOptions();

      assert.deepEqual(
        options.map(({ id, name }) => [id, name]),
        [
          ['10-static', '10-static'],
          ['8-static', '8-static'],
          ['10', '10'],
          ['8', '8'],
        ],
        'all roles are returned as options'
      );
      assert.true(this.staticListStub.calledOnceWithExactly('database', 'true'), 'static roles are listed');
      assert.true(this.dynamicListStub.calledOnceWithExactly('database', 'true'), 'dynamic roles are listed');
    });

    for (const roleType of ['static', 'dynamic']) {
      for (const status of [403, 404, 500]) {
        test(`it returns the ${roleType} roles when the other role list returns ${status}`, async function (assert) {
          const successful = roleType === 'static' ? this.staticListStub : this.dynamicListStub;
          const unsuccessful = roleType === 'static' ? this.dynamicListStub : this.staticListStub;
          successful.resolves({ keys: [`${roleType}-role`] });
          unsuccessful.rejects(getErrorResponse({ errors: ['failed'] }, status));

          const options = await this.getRoleOptions();

          assert.deepEqual(
            options.map(({ id }) => id),
            [`${roleType}-role`],
            'the accessible roles are still returned'
          );
        });
      }
    }

    test('it returns null when both role lists are forbidden', async function (assert) {
      this.staticListStub.rejects(getErrorResponse({ errors: ['permission denied'] }, 403));
      this.dynamicListStub.rejects(getErrorResponse({ errors: ['permission denied'] }, 403));

      assert.strictEqual(
        await this.getRoleOptions(),
        null,
        'null signals that the role name has to be entered manually'
      );
    });

    test('it returns an empty list when both role lists return 404', async function (assert) {
      this.staticListStub.rejects(getErrorResponse({}, 404));
      this.dynamicListStub.rejects(getErrorResponse({}, 404));

      assert.deepEqual(await this.getRoleOptions(), [], 'there are no roles to choose from');
    });

    test('it returns null when listing roles fails unexpectedly', async function (assert) {
      this.staticListStub.rejects(getErrorResponse({ errors: ['internal server error'] }, 500));
      this.dynamicListStub.rejects(getErrorResponse({ errors: ['internal server error'] }, 500));

      assert.strictEqual(
        await this.getRoleOptions(),
        null,
        'the page still loads and the role name can be entered manually'
      );
    });
  });

  test('model lists static and dynamic roles once for the count and the dropdown options', async function (assert) {
    sinon.stub(this.route, 'paramsFor').returns({ backend: 'database' });
    sinon.stub(this.route, 'fetchConnection').resolves(['conn']);
    sinon.stub(this.route, 'fetchCapabilitiesRole').resolves({});
    sinon.stub(this.route, 'fetchCapabilitiesStaticRole').resolves({});
    sinon.stub(this.route, 'fetchCapabilitiesConnection').resolves({});
    this.staticListStub.resolves({ keys: ['static-a'] });
    this.dynamicListStub.resolves({ keys: ['dynamic-a'] });

    const model = await this.route.model();

    assert.strictEqual(this.staticListStub.callCount, 1, 'static roles are listed once');
    assert.strictEqual(this.dynamicListStub.callCount, 1, 'dynamic roles are listed once');
    assert.deepEqual(model.roles, ['static-a', 'dynamic-a'], 'the role count comes from the listing');
    assert.deepEqual(
      model.roleOptions.map(({ id }) => id),
      ['static-a', 'dynamic-a'],
      'the dropdown options come from the same listing'
    );
  });
});
