.section .rodata
.global whatsapp_root_ca
whatsapp_root_ca:
.incbin "assets/certs/DigiCert_Global_Root_G2.pem"
.byte 0
.global whatsapp_media_roots
whatsapp_media_roots:
.incbin "assets/certs/WhatsApp_TLS_Roots.pem"
.byte 0
.global github_roots
github_roots:
.incbin "assets/certs/GitHub_TLS_Roots.pem"
.byte 0
