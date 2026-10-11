# Widget deployment

After changing `plugins/widgets/public-bus-config/public-bus-config.js`, copy the
updated widget to `/home/james/projects/XACT/plugins/widgets/public-bus-config.js`
and verify the installed copy matches. This is part of completing a widget change.

When updating the application manifest, synchronize its operations and resource
descriptions with `/home/james/projects/XACT/plugins/applications/public_bus.json`
while preserving the installed deployment's service accounts and tenant/scope
settings. Tell the user to hard-refresh the dashboard after installing changes.
