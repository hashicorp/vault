/**
 * Copyright IBM Corp. 2016, 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

import CreateController from './create';

export default class IdentityEditController extends CreateController {
  queryParams = ['from'];
  from = null;
}
