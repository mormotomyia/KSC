# Keycloak for KSC's integration test, version line 26.4.
# See "Supported Keycloak versions" in the README for what each line means
# and which updates Dependabot proposes for it.
FROM quay.io/keycloak/keycloak:26.4.7

ENV KC_BOOTSTRAP_ADMIN_USERNAME=admin \
    KC_BOOTSTRAP_ADMIN_PASSWORD=admin

ENTRYPOINT ["/opt/keycloak/bin/kc.sh"]
CMD ["start-dev"]
