[Unit]
Description=Ensure configuration matches image state
ConditionFirstBoot=true
Before=k8s-config-installer.service

[Service]
Type=oneshot
RemainAfterExit=yes
StandardOutput=journal+console
ExecStart=/bin/sh -c '\
    if ! grep -qxF -- {{ .IncomingReleaseDigest }} {{ .RunningReleaseDigest }}; then \
        image=$$(cat {{ .RunningReleaseDigest }} 2>/dev/null || echo "an unknown release manifest"); \
        echo "elemental-validate-image: ERROR the configuration is for release manifest {{ .IncomingReleaseDigest }}, the image is built from $$image"; \
        exit 1; \
    fi'
{{- if .KubernetesEnabled }}
ExecStart=/bin/sh -c '\
    if [ ! -f {{ .InstallScript }} ]; then \
        echo "elemental-validate-image: ERROR the configuration enables Kubernetes, the image has no Kubernetes artifacts ({{ .InstallScript }} is missing)"; \
        exit 1; \
    fi'
{{- end }}

[Install]
WantedBy=multi-user.target
RequiredBy=k8s-config-installer.service
